package proc

func GroupAlive(pgid int) bool {
	return !GroupAbsent(pgid)
}
