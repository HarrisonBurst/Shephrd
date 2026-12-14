package maincoord

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"

	"shephrd/internal/config"
	"shephrd/internal/coord"
	"shephrd/internal/coordination"
	"shephrd/internal/fault"
	"shephrd/internal/store"
)

const pinQuestion = "Which dependency report was pinned to this attempt?"

const partialQuestion = "Should I share limited interim findings while an optional check is unavailable?"
const partialAnswer = "Use report notify for supported interim findings only. State the unavailable optional check and limitations. Preserve all requirements and the original deliverable. This is not completion or approval. If uncertain, ask instead."

type pin struct {
	Progress                                                 int64
	Evidence                                                 string
	Kind, Acceptance, Deliverable                            string
	Task, Request, Run, Attempt, Revision, Input, Dependency int64
	Report, Objective, Path                                  string
}

func currentPin(tx *store.Tx, task int64, kind string) (pin, error) {
	var p pin
	p.Kind = kind
	err := tx.QueryRow(`SELECT t.id,r.seq,t.run,t.attempt,t.revision,(SELECT COALESCE(max(id),0) FROM surface_inputs),t.objective,t.acceptance,t.deliverable
 FROM tasks t JOIN original_delegations o ON o.task=t.id AND o.driver=t.driver AND o.objective=t.objective
 JOIN requests r ON r.task=t.id AND r.state='open'
 JOIN events e ON e.seq=r.seq AND e.task=t.id AND e.name='task.created' AND e.caller=t.driver AND json_extract(e.data,'$.deliverable')=t.deliverable
 JOIN runs u ON u.id=t.run AND u.task=t.id AND u.attempt=t.attempt AND u.liveness='live' AND u.stop_reason=''
 WHERE t.id=? AND t.driver='driver:main' AND t.parent IS NULL AND t.role='driver' AND t.state='running'
 AND NOT EXISTS(SELECT 1 FROM surface_inputs WHERE answered=0)
 AND NOT EXISTS(SELECT 1 FROM grants WHERE task=t.id)
 AND NOT EXISTS(SELECT 1 FROM events WHERE task=t.id AND name IN ('task.adopted','task.question','task.reply','task.message','task.result','task.pin_answer','task.partial_answer','dependency.changed'))`, task).Scan(&p.Task, &p.Request, &p.Run, &p.Attempt, &p.Revision, &p.Input, &p.Objective, &p.Acceptance, &p.Deliverable)
	if err == nil {
		switch kind {
		case "partial":
			err = tx.QueryRow(`SELECT seq,json_extract(data,'$.body') FROM events
 WHERE task=? AND attempt=? AND run=? AND name='task.progress'
 AND NOT EXISTS(SELECT 1 FROM events WHERE task=? AND name='task.notify')
 ORDER BY seq DESC LIMIT 1`, p.Task, p.Attempt, p.Run, p.Task).Scan(&p.Progress, &p.Evidence)
		case "pin":
			err = tx.QueryRow(`SELECT d.id,'a_'||a.id,i.path FROM tasks t
 JOIN attempt_inputs i ON i.task=t.id AND i.attempt=t.attempt AND i.path!=''
 JOIN dependencies b ON b.task=t.id AND b.dependency=i.dependency
 JOIN tasks d ON d.id=i.dependency AND d.driver=t.driver AND d.state='closed' AND d.reason='accepted'
 JOIN artifacts a ON a.id=i.artifact AND a.id=d.artifact AND a.task=d.id AND a.attempt=d.attempt AND a.kind='report'
 WHERE t.id=?
 AND (SELECT count(*) FROM attempt_inputs WHERE task=t.id AND attempt=t.attempt)=1
 AND (SELECT count(*) FROM dependencies WHERE task=t.id)=1
`, task).Scan(&p.Dependency, &p.Report, &p.Path)
		default:
			return pin{}, coordination.ErrPending
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return pin{}, coordination.ErrPending
	}
	return p, err
}

func RequestPin(tx *store.Tx, c coord.Caller) (any, error) {
	return requestPin(tx, c, "pin", pinQuestion)
}

func RequestPartial(tx *store.Tx, c coord.Caller) (any, error) {
	return requestPin(tx, c, "partial", partialQuestion)
}

func requestPin(tx *store.Tx, c coord.Caller, kind, question string) (any, error) {
	denied := fault.New(kind+"_unavailable", "requires a matching original delegation, live driver and available Pi main with foreground history")
	if c.Kind != "run" {
		return nil, denied
	}
	s, err := Load(tx)
	if errors.Is(err, sql.ErrNoRows) {
		s, err = manualState(tx)
	}
	interactive := s.State == "running" && s.Kind == "interactive" && s.Item == 0
	if err != nil || (!interactive && s.State != "idle") || s.PiModel == "" || !s.Ready || s.Snapshot == "" {
		return nil, denied
	}
	p, err := currentPin(tx, c.Task, kind)
	if err != nil || p.Run != c.Run || p.Attempt != c.Attempt {
		return nil, denied
	}
	var prior bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pin_reviews WHERE task=? OR (claimed=0 AND event IN (SELECT event FROM inbox_items WHERE state='pending' AND driver='driver:main')))`, p.Task).Scan(&prior); err != nil {
		return nil, err
	}
	if prior {
		return nil, denied
	}
	seq, err := tx.Emit("task."+kind, c.String(), p.Task, p.Attempt, p.Run, map[string]any{"body": question, "request": p.Request})
	if err != nil {
		return nil, err
	}
	t, err := coord.Load(tx, p.Task)
	if err != nil {
		return nil, err
	}
	if err = coord.WakeOwner(tx, t, seq); err != nil {
		return nil, err
	}
	turn, claimed := s.Turn+1, int64(0)
	if interactive {
		turn, claimed = s.Turn, s.Turn
		if _, err = tx.Exec("UPDATE "+s.interactiveTable()+" SET item=(SELECT id FROM inbox_items WHERE event=? AND driver='driver:main') WHERE id=1", seq); err != nil {
			return nil, err
		}
	}
	_, err = tx.Exec("INSERT INTO pin_reviews(event,task,binding,claimed) VALUES(?,?,?,?)", seq, p.Task, fingerprint(s.Session, turn, s.Snapshot, s.PiModel, p), claimed)
	return map[string]any{"seq": seq, "kind": kind}, err
}

func startPin(ctx context.Context, db *store.Store, cfg *config.Config, getenv config.Getenv, s State) error {
	var item int64
	err := db.Write(ctx, func(tx *store.Tx) error {
		if err := tx.QueryRow(`SELECT i.id FROM pin_reviews p JOIN inbox_items i ON i.event=p.event AND i.task=p.task WHERE i.driver='driver:main' AND i.state='pending' AND p.claimed=0 ORDER BY i.id LIMIT 1`).Scan(&item); err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE main_coordinator SET state='starting',kind='pin',turn=turn+1,item=?,pid=0,started=? WHERE session=? AND state='idle' AND turn=?`, item, store.Timestamp(tx.Now), s.Session, s.Turn)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return coordination.ErrPending
		}
		_, err = tx.Exec(`UPDATE pin_reviews SET claimed=? WHERE event=(SELECT event FROM inbox_items WHERE id=?)`, s.Turn+1, item)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	dir := TurnDir(cfg, s.Turn+1)
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	return launch(cfg, getenv, s.Token, dir)
}

func checkedPin(tx *store.Tx, cfg *config.Config, s State) (pin, error) {
	var task int64
	var binding, kind string
	err := tx.QueryRow(`SELECT p.task,p.binding,substr(e.name,6) FROM pin_reviews p JOIN events e ON e.seq=p.event AND e.task=p.task AND e.name IN ('task.pin','task.partial') JOIN inbox_items i ON i.event=p.event AND i.task=p.task
 JOIN `+s.interactiveTable()+` m ON m.item=i.id AND m.kind IN ('pin','interactive') AND m.turn=p.claimed
 WHERE i.id=? AND i.state='pending' AND i.driver='driver:main' AND p.choice='' AND p.claimed=?
 AND p.event=(SELECT max(seq) FROM events WHERE task=p.task AND name!='inbox.added')`, s.Item, s.Turn).Scan(&task, &binding, &kind)
	if err != nil {
		return pin{}, err
	}
	p, err := currentPin(tx, task, kind)
	if err != nil {
		return pin{}, err
	}
	var now State
	var ok bool
	if s.manual {
		now, err = manualState(tx)
		ok = cfg.Home == "" && cfg.Driver == "main" && len(cfg.Plugins) == 0 && now.Session == s.Session && now.Turn == s.Turn && now.PID == s.PID && now.Started == s.Started && s.PID == os.Getpid() && now.Item == s.Item
	} else {
		h := reviewHome{cfg: cfg, session: s.Session, token: s.Token, turn: s.Turn}
		ok, err = h.ConnectedMain(tx, coordination.Scope{Task: task, Request: p.Request})
		if err != nil {
			return pin{}, err
		}
		now, err = Load(tx)
	}
	if err != nil {
		return pin{}, err
	}
	if !ok || !now.Ready || now.Kind != s.Kind || now.Snapshot != s.Snapshot || now.PiModel != s.PiModel || cfg.MainPi.Model != s.PiModel || binding != fingerprint(s.Session, s.Turn, s.Snapshot, s.PiModel, p) {
		return pin{}, coordination.ErrPending
	}
	return p, nil
}

func decidePin(tx *store.Tx, cfg *config.Config, s State, choice, reason string) error {
	if strings.TrimSpace(reason) == "" || len(reason) > 1024 {
		return coordination.ErrPending
	}
	p, err := checkedPin(tx, cfg, s)
	if err != nil {
		return err
	}
	action := ""
	if choice != "pause" {
		if choice != p.Kind {
			return coordination.ErrPending
		}
		choice = "pin"
		action = p.Report
		if p.Kind == "partial" {
			action = partialAnswer
		}
		if _, err = tx.Emit("task."+p.Kind+"_answer", mainOwner.String(), p.Task, p.Attempt, p.Run, map[string]string{"body": action}); err != nil {
			return err
		}
		if _, err = coord.AckItem(tx, mainOwner, s.Item); err != nil {
			return err
		}
		t, err := coord.Load(tx, p.Task)
		if err != nil {
			return err
		}
		if err = coord.Wake(tx, t); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE pin_reviews SET choice=?,reason=?,action=?,recorded=? WHERE task=?`, choice, reason, action, store.Timestamp(tx.Now), p.Task)
	return err
}

func finishPin(ctx context.Context, db *store.Store, s State) error {
	return db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE main_coordinator SET state='idle',kind='',item=0,pid=0,started='' WHERE session=? AND turn=? AND kind='pin' AND state='running'`, s.Session, s.Turn)
		return err
	})
}
