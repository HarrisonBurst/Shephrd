package maincoord

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"shephrd/internal/config"
	"shephrd/internal/coord"
	"shephrd/internal/coordination"
	"shephrd/internal/store"
)

type reviewHome struct {
	cfg            *config.Config
	session, token string
	turn           int64
}

var mainOwner = coord.Caller{Kind: "driver", Name: "main"}

func (h reviewHome) ConnectedMain(tx *store.Tx, scope coordination.Scope) (bool, error) {
	s, err := Load(tx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if h.cfg == nil || h.cfg.Home != "" || h.cfg.Driver != "main" || len(h.cfg.Plugins) != 0 || h.token == "" || h.session == "" || h.turn <= 0 || s.Token != h.token || s.Session != h.session || s.State != "running" || s.Turn != h.turn {
		return false, nil
	}
	var owned bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t JOIN requests r ON r.task=t.id
 WHERE t.id=? AND t.parent IS NULL AND t.driver=? AND t.role='driver' AND r.seq=?)`, scope.Task, mainOwner.String(), scope.Request).Scan(&owned)
	return owned, err
}

func fingerprint(parts ...any) string {
	data, err := json.Marshal(parts)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
