//go:build windows

package fs

import (
	"errors"

	"golang.org/x/sys/windows"
)

// isInvalidName reports whether err is Windows' refusal to look a name up,
// ERROR_INVALID_NAME: a drive or a colon inside the path, or a `?`, `*`,
// `"`, `<`, `>` or `|` in a name (ResolveChecked, backlog B766).
func isInvalidName(err error) bool {
	return errors.Is(err, windows.ERROR_INVALID_NAME)
}
