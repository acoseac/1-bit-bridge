package manifest

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// TestTheJournalVerdict: the check after the settle on its -journal passes a
// file not there at its open, an empty one and one whose first byte is 0, and
// refuses, keeping each cause, every other answer of the open or the read: a
// file not there by any other step's answer, an open's not there inside
// another error or for a path the platform cannot reach, a file gone at the
// read, and a first byte that is not 0.
func TestTheJournalVerdict(t *testing.T) {
	opened := func(err error) error { return &fs.PathError{Op: "open", Path: "bridge.db-journal", Err: err} }
	notAFile := opened(fsutil.ErrLockFileNotAFile)
	fstat := &fs.PathError{Op: "fstat", Path: "bridge.db-journal", Err: fs.ErrNotExist}
	bare := fmt.Errorf("the journal: %w", fs.ErrNotExist)
	readFails := errors.New("the read fails")
	wrapped := fmt.Errorf("the journal: %w", opened(fs.ErrNotExist))
	netPath := fmt.Errorf("the network path cannot be reached: %w", fs.ErrNotExist)
	t.Cleanup(fsutil.SetUnreachableForTest(func(err error) bool { return errors.Is(err, netPath) }))
	for _, tc := range []struct {
		name       string
		open, read error
		first      byte
		want       []error
	}{
		{"absent at the open", &os.PathError{Op: "open", Err: fs.ErrNotExist}, nil, 0, nil},
		{"refused at the open", opened(fs.ErrPermission), nil, 0, []error{fs.ErrPermission}},
		{"not a regular file", notAFile, nil, 0, []error{notAFile, fsutil.ErrLockFileNotAFile}},
		{"empty", nil, io.EOF, 0, nil},
		{"gone at the read", nil, fs.ErrNotExist, 0, []error{fs.ErrNotExist}},
		{"a read that fails", nil, readFails, 0, []error{readFails}},
		{"a first byte of 0", nil, nil, 0, nil},
		{"a first byte that is not 0", nil, nil, 1, []error{ErrUnfinishedWrite}},
		{"absent at the fstat", fstat, nil, 0, []error{fstat}},
		{"absent, with no path error", bare, nil, 0, []error{bare}},
		{"absent at the open, wrapped", wrapped, nil, 0, []error{wrapped}},
		{"unreachable at the open", opened(netPath), nil, 0, []error{netPath}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := journalVerdict("bridge.db-journal", tc.open, tc.read, tc.first)
			if tc.want == nil && err != nil {
				t.Errorf("the verdict = %v; want it to pass", err)
			} else if tc.want != nil && err == nil {
				t.Errorf("the verdict passes; want it refused")
			}
			for _, w := range tc.want {
				if err != nil && !errors.Is(err, w) {
					t.Errorf("the verdict = %v; want it to keep %v", err, w)
				}
			}
		})
	}
}
