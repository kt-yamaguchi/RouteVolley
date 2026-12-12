//go:build !linux

package netcfg

import "github.com/kt-yamaguchi/routevolley/internal/i18n"

// The ports are configured on Linux only. Elsewhere (macOS for UI
// development) the settings can be read and stored but not applied.

var sysKernel kernel = otherKernel{}

type otherKernel struct{}

func (otherKernel) snapshot() (*Snapshot, error) { return nil, ErrUnsupported }

func (otherKernel) exec(Op) ([]i18n.Message, error) { return nil, ErrUnsupported }

func (otherKernel) networkd(int) bool { return false }

// RxVLANOffload is not available on this system.
func RxVLANOffload(string) (bool, error) { return false, ErrUnsupported }

// DisableRxVLANOffload is not available on this system.
func DisableRxVLANOffload(string) (bool, error) { return false, ErrUnsupported }

// SetSysctl is not available on this system.
func SetSysctl(path, val string) (*i18n.Message, error) { return nil, ErrUnsupported }

// DisableTxVLANOffload is not available on this system.
func DisableTxVLANOffload(string) (bool, error) { return false, ErrUnsupported }
