package upload

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// sessionDoc is the on-disk session manifest. It lives beside the parts as
// manifest.json, which is what lets a resume survive a bridge restart.
//
// The declaration is immutable once written; per-file progress lives in a
// separate small file so a chunk write does not rewrite a manifest that may
// list two thousand entries.
type sessionDoc struct {
	ID        string    `json:"id"`
	Root      string    `json:"root"`
	CreatedAt time.Time `json:"createdAt"`
	Overwrite bool      `json:"overwrite"`
	MaxBytes  int64     `json:"maxBytes,omitempty"`
	// Pick is CreateOptions.Pick as it came. Empty on a session made with
	// none, one written before the field existed among them; a bridge from
	// before it reads the manifest without it.
	Pick string `json:"pick,omitempty"`
	// Owner is the id of the upload token the session was begun with
	// (Manager.Receiver). Empty is the console, for a session written before the
	// field existed too.
	Owner string `json:"owner,omitempty"`
	// Proof is what was to prove a file stored in this library as the session began
	// (manifest.UploadReceipt.Proof). By the proof document says that a sync tells
	// nothing there, and the session goes by it to its end, whatever is set later.
	Proof int       `json:"proof,omitempty"`
	Files []fileDoc `json:"files"`

	// dir is the folder the manifest was found in: the session's one place,
	// which every later step uses and none looks for again. Never on the disk.
	dir string
}

type fileDoc struct {
	ID      string `json:"id"`
	RelPath string `json:"relPath"`
	Size    int64  `json:"size"`
	// Digest is an optional client-declared whole-file SHA-256, hex. When
	// present it is verified as the final byte lands.
	Digest string `json:"digest,omitempty"`
	// Modified is the client's file mtime in unix milliseconds. Fingerprint
	// is hex(sha256(head)) concatenated with hex(sha256(tail)). Both are
	// empty on a session written before resume identity existed, and a
	// session without them is not resumed.
	Modified    int64  `json:"modified,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// fileState is the DURABLE offset, and it is the only offset that counts.
//
// The staged file's own size is not authoritative: a PUT that drops mid-chunk
// leaves bytes past the last acknowledged offset, and appending after them
// would silently embed the garbage. Every open truncates back to Offset first.
//
// HashState is the marshalled running SHA-256 (108 bytes), so a resumed upload
// produces the correct whole-file hash without re-reading what it already
// staged.
type fileState struct {
	Offset    int64  `json:"offset"`
	HashState []byte `json:"hashState,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	// UpdatedAt is the clock of the last accepted chunk. The sweeper ages a
	// session from it. A meta written before the field existed leaves it
	// zero, and the sweeper then reads the meta file's mtime.
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// idLen is how many hex characters an id has.
const idLen = 32

func newID() string {
	var b [idLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is not a recoverable condition; a
		// time-derived id would silently collide.
		panic("upload: crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// isID is whether newID could have given s.
func isID(s string) bool { return len(s) == idLen && strings.Trim(s, "0123456789abcdef") == "" }

// path is where the session has its file of that name.
func (d sessionDoc) path(name string) string { return filepath.Join(d.dir, name) }

// markPrefix begins the name of an upload's mark, and of the file it is written
// through.
const markPrefix = ".begun-"

// mark is the small file a session staged outside its library leaves in the
// library's own staging folder (Create), named by the session's id and holding
// the time it was created. It says that this folder is the one the upload was
// begun for, which a bare mount point is not.
func (d sessionDoc) mark() string {
	return filepath.Join(d.Root, StagingDirName, markPrefix+filepath.Base(d.dir))
}

// staged is whether the session lies outside its library, and so not beside
// where its mark goes.
func (d sessionDoc) staged() bool { return filepath.Dir(d.dir) != filepath.Dir(d.mark()) }

// here refuses a commit whose library is without the session's mark, as the
// root guard refuses one that reads as a volume not mounted. The guard goes by
// what the index and the folder hold, so it takes a bare mount point for the
// library where nothing is indexed yet, or once something was written there. A
// session that lies in the library has no mark and is asked for none. todo is
// what the refusal says to do, and the log has what kept the mark from being
// read.
func (d sessionDoc) here(todo string) error {
	if !d.staged() {
		return nil
	}
	if _, err := os.ReadFile(d.mark()); err != nil {
		logger.Info("the library folder is without the upload's mark", "root", d.Root, "session", filepath.Base(d.dir), "err", err)
		return fmt.Errorf("the library folder is not the one the upload was begun in: the %w, or its %s folder was cleared; %s", manifest.ErrRootNotMounted, StagingDirName, todo)
	}
	return nil
}

func readJSONFile(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func (d sessionDoc) readState(fid string) (fileState, error) {
	var st fileState
	err := readJSONFile(d.path(fid+".meta"), &st)
	if os.IsNotExist(err) {
		return fileState{}, nil // never written to == offset 0
	}
	if err != nil {
		return fileState{}, err
	}
	return st, nil
}

// errIncomplete is a file that was not all sent, as far as can be seen.
var errIncomplete = errors.New("incomplete")

// stagedFile looks for a file's staged bytes. They are gone only where the
// file's record lies beside the place they had, and then both are asked of one
// open folder: by its path, a disk that goes away and comes back between two
// looks would hide the bytes and show the record. A folder that cannot be
// opened, or has neither, is errIncomplete.
func (d sessionDoc) stagedFile(fid string) (info os.FileInfo, gone bool, err error) {
	info, err = os.Stat(d.path(fid + PartSuffix))
	if !errors.Is(err, fs.ErrNotExist) {
		return info, false, err
	}
	dir, err := fsutil.OpenRoot(d.dir)
	if err == nil {
		defer dir.Close()
		if info, err = dir.Stat(fid + PartSuffix); errors.Is(err, fs.ErrNotExist) {
			_, err = dir.Stat(fid + ".meta")
			gone = err == nil
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = errIncomplete
	}
	return info, gone, err
}

// resumeHasher rebuilds the running SHA-256 from persisted state.
func resumeHasher(st fileState) (hash.Hash, error) {
	h := sha256.New()
	if len(st.HashState) == 0 {
		return h, nil
	}
	u, ok := h.(encoding.BinaryUnmarshaler)
	if !ok {
		return nil, fmt.Errorf("sha256 hash is not resumable on this Go build")
	}
	if err := u.UnmarshalBinary(st.HashState); err != nil {
		return nil, fmt.Errorf("resume hash state: %w", err)
	}
	return h, nil
}

func marshalHasher(h hash.Hash) ([]byte, error) {
	mm, ok := h.(encoding.BinaryMarshaler)
	if !ok {
		return nil, fmt.Errorf("sha256 hash is not marshalable on this Go build")
	}
	return mm.MarshalBinary()
}
