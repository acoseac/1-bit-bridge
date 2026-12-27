package backup

import (
	"errors"
	"fmt"
	"strings"
)

// Words is what a pass did once its capture had found the disk that holds the
// backups full, in one line for the command and the log, written saying
// whether a snapshot was then kept. A count is said only where it is known,
// and a prune's errors, or why it did not run, after it.
func (r Room) Words(written bool) string {
	did := fmt.Sprintf("%d older snapshot(s) and %d half-written folder(s) were removed to make room", r.Prune.Deleted, r.Prune.Reaped)
	switch {
	case errors.Is(r.PruneErr, ErrPruneGivenUp):
		did = "the prune to make room did not end in time, so what it removed is not known"
	case r.Prune.Skipped:
		did = "the prune to make room did not run, so nothing was removed"
	}
	end := "no snapshot was written"
	if written {
		end = "the snapshot was then written"
	}
	words := "the disk that holds the backups was full: " + did + ", and " + end
	for _, err := range []error{r.Prune.SkippedFor, r.PruneErr, r.Prune.ReapErr} {
		if err != nil {
			words += "; " + strings.ReplaceAll(err.Error(), "\n", "; ")
		}
	}
	return words
}

// RefusalWords is err, a capture's, as the command and the log say it: for a
// full disk what to do about it, the error after it; any other as it is.
func RefusalWords(err error) string {
	if DiskFull(err) {
		return "the disk that holds the backups is full: free space there, or keep fewer snapshots (" + err.Error() + ")"
	}
	return err.Error()
}

// StateWords is a verdict with its reason codes, as every surface shows it
// (bridge backup, the doctor, the console): "VERIFIED", or
// "FAILED: hash-mismatch".
func StateWords(s State, reasons []Reason) string {
	if len(reasons) == 0 {
		return string(s)
	}
	words := make([]string, 0, len(reasons))
	for _, r := range reasons {
		words = append(words, string(r))
	}
	return string(s) + ": " + strings.Join(words, ", ")
}

// FilesWords is v's files' verdict with its reason codes and the files that
// failed, each by its name in the snapshot, never a path:
// "FAILED: hash-mismatch (server.crt)".
func FilesWords(v Verification) string {
	s := StateWords(v.FilesState, v.FilesReasons)
	var failed []string
	for _, f := range v.FilesFailed {
		if f.Name != "" {
			failed = append(failed, f.Name)
		}
	}
	if len(failed) > 0 {
		s += " (" + strings.Join(failed, ", ") + ")"
	}
	return s
}

// Passes reports whether v is a verified recovery point with every file as
// captured: both verdicts VERIFIED, the database's UNVERIFIED only where the
// snapshot holds none because the install had none (ReasonNoDatabase).
func (v Verification) Passes() bool {
	noDatabase := v.DatabaseState == StateUnverified && len(v.DatabaseReasons) == 1 && v.DatabaseReasons[0] == ReasonNoDatabase
	return (v.DatabaseState == StateVerified || noDatabase) && v.FilesState == StateVerified
}

// CancelledOnly reports whether every non-passing verdict is INCOMPLETE with
// cancellation as its only reason, with at least one such verdict. Passing
// means VERIFIED, or for the database alone, UNVERIFIED with only ReasonNoDatabase.
func (v Verification) CancelledOnly() bool {
	databaseCancelled := v.DatabaseState == StateIncomplete && len(v.DatabaseReasons) == 1 && v.DatabaseReasons[0] == ReasonCancelled
	filesCancelled := v.FilesState == StateIncomplete && len(v.FilesReasons) == 1 && v.FilesReasons[0] == ReasonCancelled
	noDatabase := v.DatabaseState == StateUnverified && len(v.DatabaseReasons) == 1 && v.DatabaseReasons[0] == ReasonNoDatabase
	if !databaseCancelled && v.DatabaseState != StateVerified && !noDatabase {
		return false
	}
	if !filesCancelled && v.FilesState != StateVerified {
		return false
	}
	return databaseCancelled || filesCancelled
}
