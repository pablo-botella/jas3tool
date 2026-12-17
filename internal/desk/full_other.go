//go:build !unix && !windows

package desk

// diskFull tells whether something failed because there is no room left, where there is a
// way to know.
func diskFull(error) bool { return false }
