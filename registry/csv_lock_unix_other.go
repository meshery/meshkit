//go:build unix && !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package registry

import (
	"errors"
	"os"
	"syscall"
)

func fcntlLockWithRetry(fd uintptr, lockType int16) error {
	flock := syscall.Flock_t{
		Type:   lockType,
		Whence: 0,
		Start:  0,
		Len:    0,
	}
	for {
		err := syscall.FcntlFlock(fd, syscall.F_SETLKW, &flock)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func lockCSVFileExclusive(file *os.File) error {
	return fcntlLockWithRetry(file.Fd(), syscall.F_WRLCK)
}

func unlockCSVFile(file *os.File) error {
	return fcntlLockWithRetry(file.Fd(), syscall.F_UNLCK)
}
