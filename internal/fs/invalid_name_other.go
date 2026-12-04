//go:build !windows

package fs

// isInvalidName is false on every platform but Windows, where alone a stat
// refuses a name: a `C:` or a `?` is a name like any other (backlog B766).
func isInvalidName(error) bool { return false }
