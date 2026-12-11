package probe

import (
	"fmt"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// PinThread locks the calling goroutine to its OS thread and, if cpu >= 0,
// binds that thread to the CPU (design ch.6: dedicated cores for TX/RX).
func PinThread(cpu int) error {
	runtime.LockOSThread()
	if cpu < 0 {
		return nil
	}
	var mask [1024 / 64]uint64
	if cpu >= len(mask)*64 {
		return i18n.New("err.probe.cpu_too_large")
	}
	mask[cpu/64] |= 1 << (uint(cpu) % 64)
	_, _, e := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, uintptr(len(mask)*8), uintptr(unsafe.Pointer(&mask[0])))
	if e != 0 {
		return i18n.New("err.probe.cpu_pin", "cpu", strconv.Itoa(cpu), "err", fmt.Sprint(e))
	}
	return nil
}
