package hint

import (
	"errors"
	"syscall"
)

// refused tells a connection that nobody takes. This system has its own number for it.
func refused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.Errno(10061)) // WSAECONNREFUSED
}
