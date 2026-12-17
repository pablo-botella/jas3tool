// Package lock keeps a file for one program at a time.
package lock

import "errors"

// ErrTaken is why File fails: somebody else has it.
var ErrTaken = errors.New("somebody else has it")
