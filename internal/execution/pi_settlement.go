package execution

import (
	_ "embed"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

//go:embed pi-settlement.ts
var piSettlementExtension []byte

func observePiSettlement(runDir string, cmd *exec.Cmd) (reader, writer *os.File, err error) {
	path := filepath.Join(runDir, "pi-settlement.ts")
	if err := os.WriteFile(path, piSettlementExtension, 0o600); err != nil {
		return nil, nil, err
	}
	reader, writer, err = os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	pos := slices.Index(cmd.Args, "--")
	if pos == -1 {
		pos = len(cmd.Args)
	}
	cmd.Args = slices.Insert(cmd.Args, pos, "--extension", path)
	cmd.Env = append(cmd.Env, "SHEPHRD_PI_SETTLEMENT_FD="+strconv.Itoa(3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, writer)
	return reader, writer, nil
}

func readPiSettlement(reader *os.File) bool {
	if err := reader.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		return false
	}
	var marker [1]byte
	_, err := io.ReadFull(reader, marker[:])
	return err == nil && marker[0] == 'S'
}
