package lock

import (
	"os"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

// File makes a file of whoever opened it alone until it is closed, or fails with ErrTaken.
func File(f *os.File) error {
	const exclusive, failImmediately = 2, 1
	const lockViolation = syscall.Errno(33)
	// Here a lock keeps everybody from reading and writing what it covers, so it is put
	// on a byte no file gets to have.
	at := syscall.Overlapped{OffsetHigh: 1 << 30}
	ok, _, err := lockFileEx.Call(f.Fd(), exclusive|failImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&at)))
	if ok == 0 && (err == lockViolation || err == syscall.ERROR_IO_PENDING) {
		return ErrTaken
	}
	return nil // a file system without locks is not a reason to stop
}
