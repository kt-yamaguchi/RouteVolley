//go:build unix

package netcfg

import (
	"errors"
	"os"
	"syscall"
)

func flockTry(f *os.File, exclusive bool) (bool, error) {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

func flockShared(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_SH) }

func flockUnlock(f *os.File) { syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
