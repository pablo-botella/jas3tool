//go:build unix

package desk

import (
	"errors"
	"syscall"
)

// diskFull tells whether something failed because there is no room left.
func diskFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}
