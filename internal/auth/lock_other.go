//go:build !unix

package auth

// LockFile does nothing on systems without flock (RouteVolley runs on Linux).
func LockFile(path string) (func(), error) { return func() {}, nil }
