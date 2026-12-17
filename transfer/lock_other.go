//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package transfer

import "os"

// lock does nothing here: the standard library has no way to do it.
func lock(*os.File) error { return nil }
