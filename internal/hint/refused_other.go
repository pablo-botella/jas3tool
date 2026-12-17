//go:build !windows && !plan9

package hint

import (
	"errors"
	"syscall"
)

// refused tells a connection that nobody takes.
func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
