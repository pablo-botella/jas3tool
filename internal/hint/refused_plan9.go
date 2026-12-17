package hint

import "strings"

// refused tells a connection that nobody takes. Plan 9 has no numbers for errors, only
// their text.
func refused(err error) bool { return strings.Contains(err.Error(), "connection refused") }
