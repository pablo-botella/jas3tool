//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package lock

import "os"

// File does nothing here: the standard library has no way to do it.
func File(*os.File) error { return nil }
