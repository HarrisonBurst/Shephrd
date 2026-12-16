package coord

import "encoding/json"

type TaskStatus struct {
	TaskState      string `json:"task_state"`
	ExecutionState string `json:"execution_state"`
}

// TaskStatuses reads one snapshot for the task IDs already visible to the caller.
func TaskStatuses(q Querier, ids ...int64) (map[int64]TaskStatus, error) {
	statuses := make(map[int64]TaskStatus, len(ids))
	if len(ids) == 0 {
		return statuses, nil
	}
	keys, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	err = visitStatuses(q, `t.id IN (SELECT value FROM json_each(?))`, string(keys), func(id, root int64, status TaskStatus) {
		statuses[id] = status
	})
	return statuses, err
}

type TreeCounts struct {
	ActiveTrees   int `json:"active_trees"`
	UnknownTrees  int `json:"unknown_trees"`
	RunningAgents int `json:"running_agents"`
}

func DriverTreeCounts(q Querier, driver string) (TreeCounts, error) {
	running := 0
	active, unknown := make(map[int64]bool), make(map[int64]bool)
	err := visitStatuses(q, `t.root IN (SELECT id FROM tasks WHERE parent IS NULL AND driver = ?)`, driver, func(id, root int64, status TaskStatus) {
		switch status.ExecutionState {
		case "running":
			running++
			active[root] = true
		case "unknown":
			unknown[root] = true
		}
	})
	if err != nil {
		return TreeCounts{}, err
	}
	return TreeCounts{ActiveTrees: len(active), UnknownTrees: len(unknown), RunningAgents: running}, nil
}

func visitStatuses(q Querier, where, arg string, visit func(id, root int64, status TaskStatus)) error {
	rows, err := q.Query(`SELECT t.id, t.root, t.state, t.attempt,
		(t.attempt = 0 OR a.n IS NOT NULL) AND t.run IS r.id,
		COALESCE(r.attempt, 0), COALESCE(r.liveness, ''), COALESCE(r.launch_state, ''),
		COALESCE(r.pid, 0), COALESCE(r.start_time, ''), COALESCE(r.stop_reason, ''),
		COALESCE(r.exited_at, ''), r.exit_status IS NOT NULL
		FROM tasks t LEFT JOIN attempts a ON a.task = t.id AND a.n = t.attempt
		LEFT JOIN runs r ON r.id = (SELECT id FROM runs WHERE task = t.id ORDER BY generation DESC LIMIT 1)
		WHERE `+where, arg)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, root, attempt int64
		var state string
		var current, hasStatus bool
		var r Run
		if err := rows.Scan(&id, &root, &state, &attempt, &current, &r.Attempt, &r.Liveness, &r.LaunchState,
			&r.PID, &r.Start, &r.StopReason, &r.Exited, &hasStatus); err != nil {
			return err
		}
		if state == "running" {
			state = "open"
		}
		visit(id, root, TaskStatus{state, executionState(attempt, current, &r, hasStatus)})
	}
	return rows.Err()
}

func executionState(attempt int64, current bool, r *Run, hasStatus bool) string {
	if !current || r.Attempt > attempt {
		return "unknown"
	}
	if r.Liveness == "" {
		return "idle"
	}
	if r.Liveness == "exited" {
		if r.Exited == "" || r.LaunchState == "pending" || (r.LaunchState == "revoked" && (hasStatus || r.StopReason != "launch_revoked")) {
			return "unknown"
		}
		return "idle"
	}
	if r.Attempt != attempt || r.Exited != "" || hasStatus {
		return "unknown"
	}
	state := "starting"
	switch r.Liveness {
	case "starting":
		if (r.LaunchState != "pending" && r.LaunchState != "") || r.PID != 0 || r.Start != "" {
			return "unknown"
		}
	case "live":
		if r.PID <= 0 || r.Start == "" {
			return "unknown"
		}
		switch r.LaunchState {
		case "ready":
			state = "running"
		case "admitted":
		default:
			return "unknown"
		}
	default:
		return "unknown"
	}
	if r.StopReason != "" {
		return "stopping"
	}
	return state
}
