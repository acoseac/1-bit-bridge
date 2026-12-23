//go:build !unix

package fsutil

import "os"

const noWait = 0 // openNoWait says why

// openNoWait is os.Open on a system with no O_NONBLOCK to ask for. On
// Windows, the one such system the bridge ships for, opening a named pipe
// does not wait for its server (CreateFile fails with ERROR_PIPE_BUSY
// instead), so OpenAsFile's refusal of the opened file's stat is the whole
// check. The file is never left nonblocking.
func openNoWait(name string) (*os.File, bool, error) {
	f, err := os.Open(name)
	return f, false, err
}

// setBlocking has nothing to clear here: no open leaves a file nonblocking.
func setBlocking(*os.File) error { return nil }
