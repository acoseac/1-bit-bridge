package cloudcopy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// FileName is the file, in the data directory, that holds the sign-in and is
// the only copy of the secret that can end its permission. The bridge's
// snapshot leaves it out: internal/backup copies the files it names, and must
// not name this one.
const FileName = "cloud-copy.json"

const (
	fileVersion = 1
	tmpPattern  = ".cloud-copy-*.tmp"
)

// The steps of a sign-in. stepAsking lives in memory alone, and so does stepNone
// but for a sign-in that was forgotten (record.forgotten): a lost
// answer to the asking is a grant nobody knows, which runs out by itself.
const (
	stepNone    = ""        // no sign-in: the one place is free once the disk has that
	stepAsking  = "asking"  // the service is asked for a grant
	stepWaiting = "waiting" // a grant is here: the owner approves its code
	stepIssued  = "issued"  // a token is here, and the service's 204 for it is not
	stepActive  = "active"  // the 204 came: the token is good
	stepEnding  = "ending"  // the service has yet to say that the permission is over
)

// Library is the owner's library in the cloud: its address and the token that
// adds music to it, kept and given out only together, so that the token is
// never sent to another host by mistake.
type Library struct {
	URL   string
	Token Secret
	// Grant names the sign-in and opens nothing: what was made under one is told
	// from another's by it. Job.Library fills it in, and record.library does not.
	Grant string
}

// record is one state of the bridge's one sign-in. A record is replaced and
// never changed, so the goroutine's copy of one stays what it was.
type record struct {
	step        string
	byToken     pairing // whose phone began it, "" for the console; kept until the place is free
	grantID     string
	secret      Secret // deviceSecret: fetches the token and ends the permission
	code        string // what the owner approves in the app
	expires     time.Time
	poll        time.Duration
	library     Library
	libraryName string
	issue       *int64 // of the token, which an ack names; nil where the file of an active one has none
	reason      string // why the sign-in ends, or ended
	forgotten   bool   // the bridge was told to forget one, whose permission may still exist: said until another is confirmed

	// In memory alone.
	name     string // stepAsking: what the service is told this bridge is called
	approved bool   // stepWaiting: the service has said that the owner approved
}

// ending is what is left of r once it is over: what ends the permission, and
// nothing that uses it.
func (r record) ending(reason string) record {
	return record{step: stepEnding, byToken: r.byToken, grantID: r.grantID, secret: r.secret, reason: reason, forgotten: r.forgotten}
}

// none is no sign-in, once r is over for reason. Until the disk has that, the place is
// still whose it was.
func (r record) none(reason string) record {
	if reason == "" && r.forgotten {
		reason = reasonForgotten
	}
	return record{byToken: r.byToken, reason: reason, forgotten: r.forgotten}
}

// pairing is the id of a paired phone's pairing, "" for the console. Nothing else is one in
// the file: a null, or an upload token's id, would read as a sign-in of the console's.
type pairing string

func (p *pairing) UnmarshalJSON(data []byte) error {
	var id *string
	if json.Unmarshal(data, &id) != nil || id == nil || *id != "" && !auth.IsPairingID(*id) {
		return errDamaged
	}
	*p = pairing(*id)
	return nil
}

// fileForm is the file's form, and beside what a request carries the one place
// where a secret's own value is written down.
type fileForm struct {
	Version      int       `json:"version"`
	Step         string    `json:"step"`
	ByToken      pairing   `json:"byToken,omitempty"`
	GrantID      string    `json:"grantId,omitempty"`
	DeviceSecret string    `json:"deviceSecret,omitempty"`
	UserCode     string    `json:"userCode,omitempty"`
	ExpiresAt    time.Time `json:"expiresAt,omitzero"`
	PollSeconds  float64   `json:"pollSeconds,omitempty"`
	LibraryURL   string    `json:"libraryURL,omitempty"`
	LibraryName  string    `json:"libraryName,omitempty"`
	UploadToken  string    `json:"uploadToken,omitempty"`
	Issue        *int64    `json:"issue,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Forgotten    bool      `json:"forgotten,omitempty"`
}

func (r record) form() fileForm {
	return fileForm{Version: fileVersion, Step: r.step, ByToken: r.byToken, GrantID: r.grantID, DeviceSecret: r.secret.Reveal(),
		UserCode: r.code, ExpiresAt: r.expires, PollSeconds: r.poll.Seconds(),
		LibraryURL: r.library.URL, LibraryName: r.libraryName, UploadToken: r.library.Token.Reveal(), Issue: r.issue,
		Reason: r.reason, Forgotten: r.forgotten}
}

// The forms of what comes from outside, held again when the file is read:
// opaque is an id or a secret, which travel in JSON bodies and later in a
// header, and userCode is what the owner is shown.
var (
	opaque   = regexp.MustCompile(`^[!-~]{1,512}$`)
	userCode = regexp.MustCompile(`^[A-Za-z0-9-]{1,32}$`)
)

// record is the state f holds, ok only where it is a whole one.
func (f fileForm) record() (r record, ok bool) {
	if f.Step == stepNone { // that one was forgotten, and nothing else
		return record{byToken: f.ByToken, reason: reasonForgotten, forgotten: true},
			f == fileForm{Version: fileVersion, ByToken: f.ByToken, Reason: f.Reason, Forgotten: true}
	}
	r = record{step: f.Step, byToken: f.ByToken, grantID: f.GrantID, secret: NewSecret(f.DeviceSecret), reason: f.Reason, forgotten: f.Forgotten}
	ok = f.Version == fileVersion && opaque.MatchString(f.GrantID) && opaque.MatchString(f.DeviceSecret)
	if _, known := reasonWords[r.reason]; !known {
		r.reason = "" // it is for the owner to read, and holds up no sign-out
	}
	if f.Step == stepWaiting || f.Step == stepIssued {
		r.code, r.expires, r.poll = f.UserCode, f.ExpiresAt, bounded(f.PollSeconds)
		ok = ok && userCode.MatchString(f.UserCode) && !f.ExpiresAt.IsZero()
	}
	if f.Step == stepIssued || f.Step == stepActive {
		r.library, r.libraryName, r.issue = Library{URL: f.LibraryURL, Token: NewSecret(f.UploadToken)}, f.LibraryName, f.Issue
		ok = ok && libraryAddress(f.LibraryURL) && opaque.MatchString(f.UploadToken)
	}
	switch f.Step {
	case stepIssued:
		ok = ok && f.Issue != nil
	case stepWaiting, stepActive, stepEnding:
	default:
		ok = false
	}
	return r, ok
}

// errDamaged is a file that is there and holds no state this release knows. It
// quotes nothing of the file.
var errDamaged = errors.New("the file holds no sign-in this release can read")

// load is the sign-in the data directory dir holds, the zero record for none.
func load(ctx context.Context, dir string) (record, error) {
	var data []byte
	err := atomicwrite.ReadWithRetryCtx(ctx, func() (err error) {
		data, err = fsutil.ReadAsFile(filepath.Join(dir, FileName)) // which waits at no named pipe
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return record{}, nil
	}
	if err != nil {
		return record{}, err
	}
	// A key this release does not know is a newer one's, which the next write
	// would drop.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f fileForm
	if dec.Decode(&f) != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		return record{}, errDamaged
	}
	r, ok := f.record()
	if !ok {
		return record{}, errDamaged
	}
	return r, nil
}

// save makes r what dir holds: the whole file written beside the old one, 0600
// and with its owner kept, and renamed over it, or, for no sign-in, the file
// removed. A sign-in that was forgotten leaves a file that says so and holds no
// secret. nil means that it reached the disk. Where the platform can sync a
// folder, a sync that fails is a failure here too, though the new file may
// stand there already (atomicwrite.ErrLanded). Windows cannot: there the file
// alone is synced, as the upload tokens' is (auth.UploadStore).
func save(dir string, r record) error {
	path, durable := filepath.Join(dir, FileName), atomicwrite.HasDirectoryBarrier()
	if r.step == stepNone && !r.forgotten {
		err := os.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err == nil && durable {
			err = atomicwrite.SyncDirectory(dir)
		}
		return err
	}
	data, err := json.Marshal(r.form())
	if err != nil {
		return err
	}
	if !durable {
		return atomicwrite.WriteBytesInExisting(path, data, tmpPattern)
	}
	return atomicwrite.WriteBytesDurable(dir, path, data, tmpPattern)
}

// sweep removes what a crash left of a write: it holds the same secrets.
func sweep(dir string) {
	left, _ := fs.Glob(os.DirFS(dir), tmpPattern)
	for _, name := range left {
		_ = os.Remove(filepath.Join(dir, name))
	}
}
