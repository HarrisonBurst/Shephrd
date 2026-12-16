package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"shephrd/internal/coord"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

type archiveItem struct {
	*coord.Item
	Generation   int64  `json:"generation"`
	ReadRev      string `json:"read_rev"`
	RequestState string `json:"request_state,omitempty"`
}

type archivePlan struct {
	Action string                       `json:"action"`
	Items  []archiveItem                `json:"items"`
	Tasks  map[string]coord.ArchiveTask `json:"tasks"`
	Digest string                       `json:"digest,omitempty"`
}

func archiveSelection(tx *store.Tx, action, driver string, args []string) (archivePlan, error) {
	p := archivePlan{Action: action, Tasks: map[string]coord.ArchiveTask{}}
	seen := map[int64]bool{}
	for _, arg := range args {
		id, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || id <= 0 || seen[id] {
			return p, fault.New("usage", "invalid or duplicate inbox ID %q", arg)
		}
		seen[id] = true
		items, err := coord.Items(tx, `i.driver=? AND t.driver=i.driver AND i.id=? AND (i.archive_key!='')=?`, driver, id, action == "unarchive")
		if err != nil {
			return p, err
		}
		if len(items) != 1 {
			return p, fault.New("not_found", "no matching %s item %d", action, id)
		}
		i := items[0]
		if action == "archive" && (i.State != "acked" || i.Delivery.State == "retrying" || i.Delivery.Next != "" || i.Decision == "awaiting_you" || i.Event.Name == "task.pin" || i.Event.Name == "task.partial") {
			return p, fault.New("archive_protected", "item %d has pending handling, delivery or escalation", id)
		}
		var reviewing bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM question_reviews WHERE event=? AND choice='')", i.Event.Seq).Scan(&reviewing); err != nil {
			return p, err
		}
		if reviewing && action == "archive" {
			return p, fault.New("archive_protected", "item %d has pending review", id)
		}
		entry := archiveItem{Item: i}
		err = tx.QueryRow(`SELECT i.archive_generation,i.read_rev,COALESCE(r.state,'') FROM inbox_items i JOIN events e ON e.seq=i.event AND e.task=i.task LEFT JOIN requests r ON r.task=i.task AND r.seq=json_extract(e.data,'$.request') WHERE i.id=?`, id).Scan(&entry.Generation, &entry.ReadRev, &entry.RequestState)
		if err != nil {
			return p, err
		}
		p.Items = append(p.Items, entry)
		if _, ok := p.Tasks[i.Task]; !ok {
			task, err := coord.ArchiveContext(tx, i.TaskID)
			if err != nil {
				return p, err
			}
			p.Tasks[i.Task] = task
		}
	}
	data, err := json.Marshal(p)
	p.Digest = fmt.Sprintf("%x", sha256.Sum256(data))
	return p, err
}

func archiveCommand(a *app, action string) *cobra.Command {
	var apply string
	cmd := &cobra.Command{Use: action + " <id>...", Args: cobra.MinimumNArgs(1), Short: "Preview or apply an exact inbox visibility change"}
	if action == "archived" {
		cmd.Use = action
		cmd.Args = cobra.NoArgs
		cmd.Short = "List archived notifications"
	} else {
		cmd.Flags().StringVar(&apply, "apply", "", "Apply this preview digest")
	}
	cmd.RunE = a.run(func(_ *cobra.Command, args []string) (any, error) {
		caller, db, err := a.inboxOwner()
		if err != nil {
			return nil, err
		}
		driver := caller.String()
		if driver != "driver:main" || a.req.MainToken != "" {
			return nil, fault.New("no_inbox", "archive requires manual main ownership")
		}
		if action == "archived" {
			items, err := coord.Items(db, `i.driver=? AND t.driver=i.driver AND i.archive_key!=''`, driver)
			return map[string]any{"items": items}, err
		}
		var plan archivePlan
		if apply == "" {
			err = db.Write(a.ctx, func(tx *store.Tx) error { plan, err = archiveSelection(tx, action, driver, args); return err })
			return plan, err
		}
		result, err := a.mutate(func(tx *store.Tx, _ Caller) (any, error) {
			var enabled bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM main_coordinator)`).Scan(&enabled); err != nil {
				return nil, err
			}
			if enabled {
				return nil, fault.New("coordinator_owned", "manual main no longer available")
			}
			plan, err = archiveSelection(tx, action, driver, args)
			if err != nil {
				return nil, err
			}
			if apply != plan.Digest {
				return nil, fault.New("stale_revision", "selection changed; preview again")
			}
			key := ""
			if action == "archive" {
				key = apply
			}
			for _, i := range plan.Items {
				if _, err := tx.Exec(`UPDATE inbox_items SET archive_key=?,archive_generation=archive_generation+1 WHERE id=?`, key, i.ID); err != nil {
					return nil, err
				}
			}
			return map[string]any{"action": action, "applied": args, "digest": apply}, nil
		})
		if err != nil || action != "archive" {
			return result, err
		}
		cleanup := map[string]string{}
		if plan.Tasks == nil {
			cleanup["status"] = "replayed visibility receipt; inspect workspace state"
		} else if svc, err := a.artifacts(); err != nil {
			cleanup["status"] = err.Error()
		} else {
			for ref, t := range plan.Tasks {
				cleanup[ref] = svc.ReleaseArchived(a.ctx, t, apply)
			}
		}
		return map[string]any{"visibility": result, "cleanup": cleanup}, nil
	})
	return cmd
}
