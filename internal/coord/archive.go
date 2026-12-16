package coord

type ArchiveTask struct {
	ID       int64      `json:"-"`
	Revision int64      `json:"revision"`
	Latest   int64      `json:"latest"`
	Attempts []*Attempt `json:"attempts"`
}

func ArchiveContext(q Querier, id int64) (ArchiveTask, error) {
	t := ArchiveTask{ID: id}
	if err := q.QueryRow(`SELECT revision,(SELECT MAX(seq) FROM events WHERE task=tasks.id) FROM tasks WHERE id=?`, id).Scan(&t.Revision, &t.Latest); err != nil {
		return t, err
	}
	var err error
	t.Attempts, err = Attempts(q, "task=?", id)
	return t, err
}
