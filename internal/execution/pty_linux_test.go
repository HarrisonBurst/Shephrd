package execution

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func ptySlave(master *os.File) (string, error) {
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return "", err
	}
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	return "/dev/pts/" + strconv.Itoa(int(n)), err
}
