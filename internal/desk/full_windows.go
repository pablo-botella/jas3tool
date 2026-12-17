package desk

import (
	"errors"
	"syscall"
)

// diskFull tells whether something failed because there is no room left.
func diskFull(err error) bool {
	const handleDiskFull, diskFull = syscall.Errno(39), syscall.Errno(112)
	return errors.Is(err, diskFull) || errors.Is(err, handleDiskFull)
}
