package probe

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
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
		return errors.New("CPU番号が大きすぎます")
	}
	mask[cpu/64] |= 1 << (uint(cpu) % 64)
	_, _, e := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, uintptr(len(mask)*8), uintptr(unsafe.Pointer(&mask[0])))
	if e != 0 {
		return fmt.Errorf("CPU %d への割り当てに失敗しました: %v", cpu, e)
	}
	return nil
}
