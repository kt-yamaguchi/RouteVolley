//go:build !linux

package probe

import (
	"net"
	"net/netip"
	"runtime"
	"time"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Packet I/O needs Linux (AF_XDP / AF_PACKET). These stubs let the rest of
// RouteVolley (API, engine, store) be built and tested on other systems.

var errNotLinux = i18n.New("err.probe.not_linux")

func openXDPTx(string, Options) (TxPort, error)    { return nil, errNotLinux }
func openXDPRx(string, Options) (RxPort, error)    { return nil, errNotLinux }
func openPacketTx(string, Options) (TxPort, error) { return nil, errNotLinux }
func openPacketRx(string, Options) (RxPort, error) { return nil, errNotLinux }

// ResolveNeighbor is not available outside Linux.
func ResolveNeighbor(string, netip.Addr, netip.Addr, time.Duration) (net.HardwareAddr, error) {
	return nil, errNotLinux
}

// PinThread only locks the goroutine to its thread outside Linux.
func PinThread(cpu int) error {
	runtime.LockOSThread()
	if cpu >= 0 {
		return errNotLinux
	}
	return nil
}
