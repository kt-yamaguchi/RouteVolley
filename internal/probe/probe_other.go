//go:build !linux

package probe

import (
	"errors"
	"net"
	"net/netip"
	"runtime"
	"time"
)

// Packet I/O needs Linux (AF_XDP / AF_PACKET). These stubs let the rest of
// RouteVolley (API, engine, store) be built and tested on other systems.

var errNotLinux = errors.New("プローブの送受信は Linux でのみ動作します")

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
