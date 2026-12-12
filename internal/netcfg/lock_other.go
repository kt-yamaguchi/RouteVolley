//go:build !unix

package netcfg

import "os"

// RouteVolley runs on Linux; elsewhere the port lock does nothing.

func flockTry(f *os.File, exclusive bool) (bool, error) { return true, nil }

func flockShared(f *os.File) error { return nil }

func flockUnlock(f *os.File) {}
