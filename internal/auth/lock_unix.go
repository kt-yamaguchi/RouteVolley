//go:build unix

package auth

import (
	"os"
	"syscall"
)

// LockFile takes an exclusive lock on path (created if missing) so that
// `routevolley serve` and the `routevolley user` commands do not update the
// same file at once. Call the returned function to release it.
func LockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
