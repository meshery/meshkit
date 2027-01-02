//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package registry

import (
	"errors"
	"os"
	"syscall"
)

func flockWithRetry(fd int, how int) error {
	for {
		err := syscall.Flock(fd, how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func lockCSVFileExclusive(file *os.File) error {
	return flockWithRetry(int(file.Fd()), syscall.LOCK_EX)
}

func unlockCSVFile(file *os.File) error {
	return flockWithRetry(int(file.Fd()), syscall.LOCK_UN)
}
