package trash

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// originRecord is the library root a trashed file came from, and the path
// of that file relative to the root. The manifest path's meaning changes
// when a root is added or removed, so the restore reads this instead of
// interpreting the stored path under whatever layout is current.
type originRecord struct {
	Root string `json:"root"`
	Rel  string `json:"rel"`
}

const originWriteFailed = "could not record which library root this file came from"

const originLeftInTrash = "could not record which library root this file came from, and the file is still in the trash"

// originSidecar sits beside the trashed audio file. Its name begins with a
// dot, which validRel refuses, so List can never hand it out as an entry.
func originSidecar(audio string) string {
	return filepath.Join(filepath.Dir(audio), "."+filepath.Base(audio)+".bridge-root")
}

// sidecarUnder is the only path a root record is written or removed at.
// It is the trash directory joined with the remainder of the sidecar, and
// a remainder that leaves the trash directory is refused. originSidecar
// alone is a sibling of whatever audio path it is given.
func sidecarUnder(trashDir, audio string) (string, error) {
	if trashDir == "" || !filepath.IsAbs(trashDir) {
		return "", errors.New("trash: root record")
	}
	rel, err := filepath.Rel(trashDir, originSidecar(audio))
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("trash: root record")
	}
	return filepath.Join(trashDir, rel), nil
}

// hiddenTrashPath reports whether a file's slash-separated path, below a
// library root or below a stamp of the trash, has a segment its leading dot
// hides. It is the one dot rule of what may be trashed, listed, swept and
// restored (validRel, List, Sweep, checkOriginRecord).
//
// A folder is judged as the library's own walks judge it (fsutil.HiddenDir),
// so a track in "...And Justice for All" can be deleted and put back. The last
// segment is always a file, and any leading dot hides one: the root record
// beside a trashed "01.flac" is ".01.flac.bridge-root", one dot and a digit,
// which judged as a folder would be listed as an entry and counted by the
// sweep.
func hiddenTrashPath(rel string) bool {
	dirs, file := path.Split(rel)
	for _, seg := range strings.Split(dirs, "/") {
		if fsutil.HiddenDir(seg) {
			return true
		}
	}
	return strings.HasPrefix(file, ".")
}

func writeOriginRecord(trashDir, audio, root, rel string) error {
	rec := originRecord{Root: root, Rel: rel}
	if err := checkOriginRecord(rec); err != nil {
		return err
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	side, err := sidecarUnder(trashDir, audio)
	if err != nil {
		return err
	}
	// The temp name starts with a dot so a crash mid-write leaves something
	// List and the sweep count both skip.
	return atomicwrite.WriteBytes(side, data, ".bridge-root-*")
}

func readOriginRecord(path string) (originRecord, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return originRecord{}, err
	}
	var rec originRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return originRecord{}, err
	}
	if err := checkOriginRecord(rec); err != nil {
		return originRecord{}, err
	}
	return rec, nil
}

func checkOriginRecord(rec originRecord) error {
	if rec.Root == "" || strings.ContainsRune(rec.Root, 0) || !filepath.IsAbs(rec.Root) {
		return errors.New("trash: root record")
	}
	if rec.Rel == "" || strings.ContainsRune(rec.Rel, 0) || strings.Contains(rec.Rel, `\`) {
		return errors.New("trash: root record")
	}
	for _, seg := range strings.Split(rec.Rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("trash: root record")
		}
	}
	if hiddenTrashPath(rec.Rel) {
		return errors.New("trash: root record")
	}
	return nil
}

func removeOriginRecord(trashDir, audio string) {
	side, err := sidecarUnder(trashDir, audio)
	if err != nil {
		return
	}
	_ = os.Remove(side)
}
