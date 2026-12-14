package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"shephrd/internal/coord"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

const viewerFile = "SHEPHRD_VIEWER_FILE"

type viewerCredential struct {
	ID        string `json:"id"`
	Transport string `json:"transport"`
	Owner     string `json:"owner"`
}

func viewerID(secret []byte) string {
	digest := sha256.Sum256(secret)
	return hex.EncodeToString(digest[:])
}

func viewerDenied() error {
	return fault.New("viewer_denied", "use a current, dedicated inbox viewer credential for view or mark read only")
}

func (a *app) viewerAdmin(_ *cobra.Command, args []string) (any, error) {
	if !a.origin.Local || a.origin.As != "" || hasToken(a.req) {
		return nil, viewerDenied()
	}
	db, err := a.store()
	if err != nil {
		return nil, err
	}
	switch {
	case slices.Equal(args, []string{"list"}):
		rows, err := db.QueryContext(a.ctx, `SELECT id,transport,owner FROM inbox_viewers ORDER BY id`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		viewers := []viewerCredential{}
		for rows.Next() {
			var v viewerCredential
			if err := rows.Scan(&v.ID, &v.Transport, &v.Owner); err != nil {
				return nil, err
			}
			viewers = append(viewers, v)
		}
		return map[string]any{"viewers": viewers}, rows.Err()
	case len(args) == 2 && args[0] == "revoke":
		if b, err := hex.DecodeString(args[1]); err != nil || len(b) != sha256.Size || hex.EncodeToString(b) != args[1] {
			return nil, fault.New("usage", "expected a viewer ID")
		}
		_, err := db.ExecContext(a.ctx, `DELETE FROM inbox_viewers WHERE id=?`, args[1])
		return map[string]string{"revoked": args[1]}, err
	case slices.Equal(args, []string{"issue", "ssh"}), len(args) == 3 && args[0] == "issue" && args[1] == "local" && filepath.IsAbs(args[2]):
		secret := make([]byte, 32)
		rand.Read(secret)
		v := viewerCredential{viewerID(secret), args[1], "driver:main"}
		if v.Transport == "local" {
			f, err := os.OpenFile(args[2], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return nil, err
			}
			_, err = f.Write(secret)
			if err = errors.Join(err, f.Close()); err != nil {
				return nil, err
			}
		}
		_, err := db.ExecContext(a.ctx, `INSERT INTO inbox_viewers(id,transport,owner) VALUES(?,?,?)`, v.ID, v.Transport, v.Owner)
		return v, err
	default:
		return nil, fault.New("usage", "inbox viewer issue local <absolute-path> | issue ssh | list | revoke <id>")
	}
}

func hasToken(r Request) bool { return r.RunToken != "" || r.CallToken != "" || r.MainToken != "" }

func (a *app) viewerCredential() (viewerCredential, error) {
	path := a.getenv(viewerFile)
	if hasToken(a.req) || a.origin.Host != "" {
		return viewerCredential{}, viewerDenied()
	}
	if !a.origin.Local && path == "" && strings.HasPrefix(a.origin.As, "viewer:") {
		return viewerCredential{ID: strings.TrimPrefix(a.origin.As, "viewer:"), Transport: "ssh"}, nil
	}
	if !a.origin.Local || a.origin.As != "" || !filepath.IsAbs(path) {
		return viewerCredential{}, viewerDenied()
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() != 32 {
		return viewerCredential{}, viewerDenied()
	}
	secret, err := os.ReadFile(path)
	if err != nil || len(secret) != 32 {
		return viewerCredential{}, viewerDenied()
	}
	return viewerCredential{ID: viewerID(secret), Transport: "local"}, nil
}

func (v viewerCredential) scope(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	var owner string
	err := db.QueryRowContext(ctx, `SELECT owner FROM inbox_viewers WHERE id=? AND transport=?`, v.ID, v.Transport).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", viewerDenied()
	}
	return owner, err
}

type viewerBackend interface {
	Snapshot(ctx context.Context, db *store.Store, owner string) (json.RawMessage, error)
	MarkRead(ctx context.Context, tx *store.Tx, owner string, id int64, rev string) error
}

type inboxFeed struct{}

func (inboxFeed) Snapshot(ctx context.Context, db *store.Store, owner string) (json.RawMessage, error) {
	tx, err := db.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	view, err := coord.InboxView(tx, owner)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

func (inboxFeed) MarkRead(_ context.Context, tx *store.Tx, owner string, id int64, rev string) error {
	return coord.MarkInboxRead(tx, owner, id, rev)
}

func viewerRequest(args []string) bool {
	return len(args) >= 2 && args[0] == "inbox" && (args[1] == "view" || args[1] == "mark")
}

func (a *app) viewer(feed viewerBackend) (Response, error) {
	v, err := a.viewerCredential()
	if err != nil {
		return Response{}, err
	}
	args := a.req.Argv
	if !viewerRequest(args) {
		return Response{}, viewerDenied()
	}
	db, err := a.store()
	if err != nil {
		return Response{}, err
	}
	if args[1] == "mark" {
		if len(args) != 6 || args[3] != "read" || args[4] != "--rev" || strings.TrimSpace(args[5]) == "" {
			return Response{}, viewerDenied()
		}
		id, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != args[2] {
			return Response{}, fault.New("usage", "expected a positive inbox ID")
		}
		rev := args[5]
		err = db.Write(a.ctx, func(tx *store.Tx) error {
			owner, err := v.scope(a.ctx, tx)
			if err != nil {
				return err
			}
			if feed == nil {
				return viewerUnavailable()
			}
			return feed.MarkRead(a.ctx, tx, owner, id, rev)
		})
		if err != nil {
			return Response{}, err
		}
		out, err := json.Marshal(map[string]any{"id": id, "rev": rev, "read": true})
		return Response{Result: out}, err
	}
	watch := len(args) == 3 && args[2] == "--watch"
	if len(args) != 2 && !watch {
		return Response{}, viewerDenied()
	}
	var last []byte
	var sent time.Time
	for {
		owner, err := v.scope(a.ctx, db)
		if err != nil {
			return Response{}, err
		}
		if feed == nil {
			return Response{}, viewerUnavailable()
		}
		snapshot, err := feed.Snapshot(a.ctx, db, owner)
		if err != nil {
			return Response{}, err
		}
		var header struct {
			Version int
			Items   []json.RawMessage
		}
		if json.Unmarshal(snapshot, &header) != nil || header.Version != 1 || header.Items == nil {
			return Response{}, viewerUnavailable()
		}
		line, err := json.Marshal(snapshot)
		if err != nil {
			return Response{}, err
		}
		if !bytes.Equal(line, last) || time.Since(sent) >= 15*time.Second {
			if _, err := v.scope(a.ctx, db); err != nil {
				return Response{}, err
			}
			if !watch {
				return Response{Result: line}, nil
			}
			if n, err := a.stream.Write(append(line, '\n')); err != nil {
				return Response{}, err
			} else if n != len(line)+1 {
				return Response{}, io.ErrShortWrite
			}
			last, sent = line, time.Now()
		}
		select {
		case <-a.ctx.Done():
			return Response{Streamed: true}, nil
		case <-time.After(time.Second):
		}
	}
}

func viewerUnavailable() error {
	return fault.New("viewer_unavailable", "no valid inbox snapshot backend; reconnect with inbox view")
}
