package backup

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/google/uuid"
)

const playerInitialized = "player-initialized"
const playerFloorDiscarded = "player-floor-discarded.json"

// playerEntry decides presence by the directory entry, including dangling links.
func playerEntry(dir, name string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// playerMarker treats damaged entries conservatively as present. Only a whole,
// newer version can require a newer bridge. A discard is recorded independently
// in both local markers before any allocation state is removed.
type playerMarker struct {
	Version int  `json:"version"`
	Sealed  bool `json:"sealed,omitempty"`
	Minted  bool `json:"minted,omitempty"`
}

// markerRefusal is a local marker an operation will not read as it stands: a
// whole, newer version. Its text carries its remedy, so a caller adds none of
// its own. An entry that is not a regular file is never refused: it is kept
// as present evidence (ensurePlayerMarker).
type markerRefusal string

func (e markerRefusal) Error() string { return string(e) }

// accessError is an error a step on the player's local state met, tagged
// where it happened with what its remedy must cover: the data directory, and
// the entry the step named, if it named one, with the access the step needed
// on that entry. Its text is the error's own: only the advice reads the tag
// (remedy), and only for a permission error.
type accessError struct {
	dir    string
	entry  string // "" for a step at the data directory alone
	access string // the access the step needed on the entry: "read", "read and write" or ""
	err    error
}

func (e *accessError) Error() string { return e.err.Error() }
func (e *accessError) Unwrap() error { return e.err }

// remedy is e's advice on goos: the directory's remedy for a step at the data
// directory alone, the union for a step that named an entry.
func (e *accessError) remedy(goos string) string {
	if e.entry == "" {
		return directoryRemedy(goos, e.dir)
	}
	return entryRemedy(goos, e.dir, e.entry, e.access)
}

// directoryAccess tags err, when there is one, as a failure at the data
// directory alone: an Lstat of an entry, which searches it, and a barrier,
// which opens the directory to sync it and creates nothing. Which access
// failed varies with the step, so its remedy names them all
// (directoryRemedy).
func directoryAccess(dir string, err error) error {
	if err == nil {
		return nil
	}
	return &accessError{dir: dir, err: err}
}

// entryAccess tags err, when there is one, as a failure of a step that names
// the entry dir/name: a marker's read or durable write, the lock file's open
// or lock. The directory, the entry, or what the entry links to may each have
// refused it, and no step tells them apart: the remedy is their union
// (entryRemedy), so it always suffices. access is what the step needed on
// the entry itself, or "" when that is the directory's alone.
func entryAccess(dir, name, access string, err error) error {
	if err == nil {
		return nil
	}
	return &accessError{dir: dir, entry: name, access: access, err: err}
}

// lockFileFailure tags a failure to open or lock dir's server.lock, which is
// opened for reading and writing and created when it is missing.
func lockFileFailure(dir string, err error) error {
	return entryAccess(dir, "server.lock", "read and write", err)
}

// markerWriteFailure tags a failure of a marker's durable write, which
// creates a temporary file in dir and renames it over dir/name.
func markerWriteFailure(dir, name string, err error) error {
	return entryAccess(dir, name, "", err)
}

// directoryRemedy is the one remedy a failure at the data directory alone
// takes on goos: on unix, read, write and search access to dir and the
// search of each directory above it, or an immutable or append-only flag or
// an ACL cleared on dir; on Windows, full control of dir.
func directoryRemedy(goos, dir string) string {
	if goos == "windows" {
		return "restore full control of the data directory " + dir
	}
	return "restore read, write and search (execute) access to the data directory " + dir +
		" and each directory above it, or clear an immutable or append-only flag or ACL on it"
}

// entryRemedy is the union a failure of a step naming dir/name takes on goos.
// On unix: the access the step needed on the entry, when there is one; the
// directory's remedy; any immutable or append-only flag or ACL on the entry
// or on what it links to, or a link replaced by a regular file; and, in a
// sticky directory, the entry's owner. On Windows: full control of the
// directory and of the entry, which covers its access, and its read-only
// attribute cleared, or a link replaced by a regular file; and any program
// holding it open closed.
func entryRemedy(goos, dir, name, access string) string {
	path := entryPath(goos, dir, name)
	if goos == "windows" {
		return "restore full control of the data directory " + dir + " and of " + path +
			", and clear its read-only attribute, or replace a link at " + path +
			" with a regular file; and close any program holding " + path + " open"
	}
	remedy := directoryRemedy(goos, dir) + "; and clear any immutable or append-only flag or ACL on " + path +
		" and on what it links to, or replace a link at " + path + " with a regular file; and either own " + path +
		" or clear the sticky bit on " + dir
	if access != "" {
		remedy = "restore " + access + " access to " + path + "; " + remedy
	}
	return remedy
}

// entryPath is dir/name spelled with goos's separator: filepath.Join's on the
// platform the bridge runs on, for the cleaned directories it is given.
func entryPath(goos, dir, name string) string {
	sep := "/"
	if goos == "windows" {
		sep = `\`
	}
	return strings.TrimSuffix(dir, sep) + sep + name
}

// playerMarkerState reads a local marker and logs nothing: only a start's
// preflight says anything about a damaged player-initialized, and only where
// following its advice is safe (CheckPlayerStart).
func playerMarkerState(dir, name string) (present, valid bool, m playerMarker, err error) {
	st, valid, m, err := markerEntry(dir, name)
	return st != nil, valid, m, err
}

// markerEntry is playerMarkerState with the entry's Lstat, nil when there is
// none. ensurePlayerMarker takes the entry's kind from this one Lstat too.
// The Lstat's failure is the directory's (directoryAccess); the marker's open
// and read name the marker (entryAccess).
func markerEntry(dir, name string) (st fs.FileInfo, valid bool, m playerMarker, err error) {
	path := filepath.Join(dir, name)
	st, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, m, nil
	}
	if err != nil {
		return nil, false, m, directoryAccess(dir, err)
	}
	if !st.Mode().IsRegular() {
		return st, false, m, nil
	}
	b, err := readMarker(path)
	if err != nil {
		return st, false, m, entryAccess(dir, name, "read", err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if len(b) > 128 || d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF {
		return st, false, playerMarker{}, nil
	}
	if m.Version > 1 {
		return st, false, m, markerRefusal(name + " has a newer version; use a newer bridge")
	}
	return st, m.Version == 1, m, nil
}

// readMarker opens a local marker and reads at most one byte more than a
// whole one holds: readMarkerBytes. A test swaps it to inject an open or read
// error no real fixture gives, and puts it back in t.Cleanup.
var readMarker = readMarkerBytes

// readMarkerBytes opens path without waiting (fsutil.OpenAsFile) and reads at
// most 129 bytes of it.
func readMarkerBytes(path string) ([]byte, error) {
	f, _, err := fsutil.OpenAsFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 129))
}

// markerNotice is what a start's preflight owes a damaged player-initialized
// beside a readable floor that names the current player-uuid and is not
// exhausted (damagedMarkerNotice). Everywhere else a damaged marker gets no
// advice: beside a lost floor it is the evidence the floor existed, and
// moving it aside would make a UUID beside it read as the upgrade state.
type markerNotice int

const (
	noMarkerNotice markerNotice = iota
	// moveAsideNotice: moving the marker aside is safe. Start re-ensures it,
	// and beside any seal entry completion records it sealed and minted: a
	// seal entry that is not a regular file is kept, never opened or
	// followed (ensurePlayerMarker), and counts as a seal here too.
	moveAsideNotice
	// soleSealNotice: the marker's sealed bit is the only intact seal record
	// (playerRestoresSealed honours it), beside a seal file that is missing or
	// a regular file whose bytes do not read as a seal. Moved aside beside a
	// missing one, the next start would write an unsealed marker and identity
	// restores would reopen; the advice keeps the intact record either way.
	soleSealNotice
)

// warnPlayerMarker logs n. CheckPlayerStart alone calls it, once per call:
// serve boot's preflight, once per boot, which covers the player serve
// starts then, and bind's. Marker reads, the minter and every other
// lifecycle operation log nothing, and no state outlives the call, so a
// second boot in one process warns again.
func warnPlayerMarker(n markerNotice) {
	switch n {
	case moveAsideNotice:
		logging.Component("player").Warn("player initialization marker is damaged", "file", playerInitialized,
			"remedy", "move it aside: player-ids.json names the current player-uuid, so start re-ensures it, and beside a discard seal, completion records it sealed and minted")
	case soleSealNotice:
		logging.Component("player").Warn("player initialization marker is damaged and holds the only intact discard seal", "file", playerInitialized, "seal", playerFloorDiscarded,
			"remedy", "keep it: do not move or delete it, because player-floor-discarded.json is missing or damaged, so this marker's seal is the only intact record that keeps player identity restores refused; the player runs as it is; bridge reset-player --discard-floor rewrites both seal records and gives up this identity and its queue")
	}
}

// damagedMarkerNotice is the notice checkPlayerStart returns once the floor
// is present and readable, names the current UUID and is not exhausted. It
// reads only the two local markers, never UUID bytes. A seal entry that is
// not a regular file is a seal: completion keeps it without opening or
// following it and seals the marker again beside it, so moving the marker
// aside is safe there.
func damagedMarkerNotice(dir string) (markerNotice, error) {
	present, valid, m, err := playerMarkerState(dir, playerInitialized)
	if err != nil || !present || valid {
		return noMarkerNotice, err
	}
	if m.Sealed {
		_, sealValid, _, err := playerMarkerState(dir, playerFloorDiscarded)
		if err != nil {
			return noMarkerNotice, err
		}
		notAFile, err := playerEntryNotAFile(dir, playerFloorDiscarded)
		if err != nil {
			return noMarkerNotice, err
		}
		if !sealValid && !notAFile {
			return soleSealNotice, nil
		}
	}
	return moveAsideNotice, nil
}

// playerEntryNotAFile reports whether dir holds an entry named name that is
// not a regular file, from an Lstat that never follows it.
func playerEntryNotAFile(dir, name string) (bool, error) {
	st, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, directoryAccess(dir, err)
	}
	return !st.Mode().IsRegular(), nil
}

func readPlayerMarker(dir, name string) (bool, error) {
	present, _, _, err := playerMarkerState(dir, name)
	return present, err
}

// playerRestoresSealed reads independent evidence; a damaged seal is still a
// seal. The initialized marker's sealed bit survives loss of the seal file.
func playerRestoresSealed(dir string) (bool, error) {
	sealed, err := readPlayerMarker(dir, playerFloorDiscarded)
	if sealed || err != nil {
		return sealed, err
	}
	_, _, m, err := playerMarkerState(dir, playerInitialized)
	return m.Sealed, err
}

// ensurePlayerMarker preserves existing bytes and reestablishes their barrier.
// An entry that is not a regular file is preserved too, never opened or
// followed. At the seal path it is still a seal (playerRestoresSealed), and
// completion records the seal in player-initialized beside it. Refusing it,
// with a remedy to move it aside, would send the operator to drop the box's
// only seal record. Only discard repairs it (sealPlayerMarker). The entry's
// kind is the one Lstat's that read it (markerEntry); the barrier is the
// directory's (directoryAccess), the write names the marker
// (markerWriteFailure).
func ensurePlayerMarker(dir, name string) error {
	st, _, _, err := markerEntry(dir, name)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	if st != nil {
		barrier := path
		if !st.Mode().IsRegular() {
			// A sibling's barrier, so nothing opens or follows the entry.
			barrier = filepath.Join(dir, ".player-marker-barrier")
		}
		return directoryAccess(dir, atomicwrite.ProbeDurable(dir, barrier))
	}
	return markerWriteFailure(dir, name, atomicwrite.WriteBytesDurable(dir, path, []byte("{\"version\":1}\n"), ".player-marker-*.tmp"))
}

// sealPlayerMarker repairs damaged markers only in explicit discard. A bad
// entry, of any kind, is replaced and never removed
// (atomicwrite.ReplaceDurable): the fresh record is staged and synced beside
// it first; then the entry is renamed aside, which preserves it for
// inspection and never opens a FIFO or follows a link, and the fresh record
// renamed into its place; a refused rename puts the entry back. The name is
// empty only between those two renames, or when the entry cannot be put
// back, and either loses the record it held, so discard repairs a record
// only while the other holds a durable seal (resetPlayer).
func sealPlayerMarker(dir, name string) error {
	present, valid, m, err := playerMarkerState(dir, name)
	if err != nil {
		return err
	}
	if valid && (name == playerFloorDiscarded || m.Sealed) {
		return ensurePlayerMarker(dir, name)
	}
	path := filepath.Join(dir, name)
	sealed := []byte("{\"version\":1,\"sealed\":true}\n")
	if !present || valid {
		return atomicwrite.WriteBytesDurable(dir, path, sealed, ".player-marker-*.tmp")
	}
	suffix, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	return atomicwrite.ReplaceDurable(dir, path, path+".discarded-"+suffix.String(), sealed, ".player-marker-*.tmp")
}

// discardSealFailed is a discard that stopped at its seal record name,
// before it discarded anything: its error, and the advice to run it again,
// since a run completes every step. A marker a newer bridge wrote keeps its
// own remedy (markerRefusal).
func discardSealFailed(name string, err error) error {
	var refusal markerRefusal
	if errors.As(err, &refusal) {
		return err
	}
	return fmt.Errorf("discard stopped at %s before it discarded anything: %w; run bridge reset-player --discard-floor again once its cause is fixed", name, err)
}

// completePlayerSeal closes an interrupted or older discard's second record.
// It says whether it wrote it: written once that write has landed, its answer
// nil or atomicwrite.ErrLanded.
// The caller holds server.lock. Recheck the first record's durability before
// adding independent evidence; never turn a consumed exemption back on.
func completePlayerSeal(dir string) (written bool, err error) {
	sealed, err := readPlayerMarker(dir, playerFloorDiscarded)
	if err != nil {
		return false, err
	}
	present, valid, m, err := playerMarkerState(dir, playerInitialized)
	if err != nil || !sealed && !m.Sealed {
		return false, err
	}
	if valid && m.Sealed && m.Minted {
		return false, nil
	}
	if sealed {
		if err := ensurePlayerMarker(dir, playerFloorDiscarded); err != nil {
			return false, err
		}
	}
	// A damaged second record still counts as present. Keep it for the
	// floor-loss checks; a matching readable floor still permits start.
	if present && !valid {
		return false, nil
	}
	evidence, err := playerAllocationEvidence(dir)
	if err != nil {
		return false, err
	}
	if m.Sealed && !evidence {
		return false, nil
	}
	m.Minted = m.Minted || evidence
	m.Version, m.Sealed = 1, true
	err = writePlayerMarker(dir, m)
	return err == nil || errors.Is(err, atomicwrite.ErrLanded), err
}

// playerAllocationEvidence spends a sealed marker's one-shot exemption even
// when an older writer left no minted bit. Entry presence alone is evidence.
func playerAllocationEvidence(dir string) (bool, error) {
	for _, name := range []string{engine.ReservationFileName, config.PlayerUUIDFile, "player-queue.json"} {
		present, err := playerEntry(dir, name)
		if err != nil {
			return false, directoryAccess(dir, err)
		}
		if present {
			return true, nil
		}
	}
	return false, nil
}

func writePlayerMarker(dir string, m playerMarker) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return markerWriteFailure(dir, playerInitialized, atomicwrite.WriteBytesDurable(dir, filepath.Join(dir, playerInitialized), append(b, '\n'), ".player-marker-*.tmp"))
}

// markPlayerMinted consumes a discard's exemption after the floor is durable
// and before the UUID is published. Ordinary initialization preserves bytes.
func markPlayerMinted(dir string) error {
	_, valid, m, err := playerMarkerState(dir, playerInitialized)
	if err != nil {
		return err
	}
	if valid && m.Sealed && !m.Minted {
		m.Minted = true
		return writePlayerMarker(dir, m)
	}
	return ensurePlayerMarker(dir, playerInitialized)
}

// AdoptPlayerState completes local discard evidence and adopts a UUID-only
// upgrade, without minting an identity on a pristine box. The caller holds the
// exclusive server.lock, even when the player is disabled.
func AdoptPlayerState(dir string) error { return adoptPlayerState(dir, rand.Reader) }

// adoptPlayerState is AdoptPlayerState whose adoption draws its random part
// from random: restore's own source (RestoreOptions.Random), so a restore
// onto a UUID-only box reads it twice, the adoption's draw first.
func adoptPlayerState(dir string, random io.Reader) error {
	if _, err := completePlayerSeal(dir); err != nil {
		return err
	}
	adopt, err := unstartedPlayer(dir)
	if err != nil || !adopt {
		return err
	}
	_, _, err = ensurePlayerUUID(dir, random)
	return err
}

// tryLock is the lock a backup tries on server.lock, for its seal completion
// and its adoption: fsutil.TryLock. A test swaps it to inject a lock error and
// puts it back in t.Cleanup.
var tryLock = fsutil.TryLock

// errSealCompletionBusy is a backup's seal completion that another lifecycle
// writer's server.lock defers. It is the one completion failure that is
// deferred: that holder, or the next lifecycle operation, completes it.
var errSealCompletionBusy = errors.New("player seal completion is busy: another bridge process holds server.lock, and the next lifecycle operation (serve boot, start, bind, reset or restore) completes it")

// completeCapturedPlayerSeal serializes a backup's local marker upgrade with
// every lifecycle writer. A normal live backup needs no exclusive lock. Only
// a busy lock defers the upgrade (errSealCompletionBusy); any other failure
// is logged as failed, with the advice its cause supports
// (sealCompletionFailed).
func completeCapturedPlayerSeal(dir string) error {
	sealed, err := readPlayerMarker(dir, playerFloorDiscarded)
	if err != nil {
		return sealCompletionFailed(err)
	}
	present, valid, m, err := playerMarkerState(dir, playerInitialized)
	if err != nil {
		return sealCompletionFailed(err)
	}
	if !sealed && !m.Sealed || valid && m.Sealed && m.Minted {
		return nil
	}
	if present && !valid {
		if sealed {
			if err := ensurePlayerMarker(dir, playerFloorDiscarded); err != nil {
				return sealCompletionFailed(err)
			}
		}
		return nil
	}
	if m.Sealed {
		evidence, err := playerAllocationEvidence(dir)
		if err != nil {
			return sealCompletionFailed(err)
		}
		if !evidence {
			return nil
		}
	}

	f, err := openSealLock(dir)
	if err != nil {
		return sealCompletionFailed(err)
	}
	defer f.Close()
	if err := tryLock(f); err != nil {
		if errors.Is(err, fsutil.ErrLocked) {
			return fmt.Errorf("%w: %w", errSealCompletionBusy, err)
		}
		return sealCompletionFailed(lockFileFailure(dir, err))
	}
	defer fsutil.Unlock(f)
	if _, err := completePlayerSeal(dir); err != nil {
		return sealCompletionFailed(err)
	}
	return nil
}

// openSealLock opens server.lock for a backup's seal completion and its
// adoption, a failure tagged with the lock file's union (lockFileFailure):
// whatever the entry is, a regular file, a link, or nothing the open could
// create, the union covers it.
func openSealLock(dir string) (*os.File, error) {
	f, err := fsutil.OpenLockFile(dir, "server.lock")
	if err != nil {
		return nil, lockFileFailure(dir, err)
	}
	return f, nil
}

// sealCompletionFailed is a backup's seal completion that failed for any
// reason but a busy lock, advised for this platform (sealCompletionAdvice).
func sealCompletionFailed(err error) error { return sealCompletionAdvice(runtime.GOOS, err) }

// sealCompletionAdvice is a failed seal completion's warning on goos. It is
// never called deferred: it keeps its error and advises by cause, claiming no
// more than the cause supports. A marker refusal keeps its own remedy, and a
// read-only data directory says so; both stop the next serve boot and start
// too. A permission error takes the remedy its step tagged it with
// (accessError): the directory's for a step at the data directory alone, the
// union for a step that named an entry; serve boot and start fail on it too
// when they run as the user the backup ran as, which a CLI backup need not
// share with serve. Anything else, an interrupted or refused lock or an I/O
// error, need not recur and keeps only its error.
func sealCompletionAdvice(goos string, err error) error {
	var refusal markerRefusal
	var access *accessError
	switch {
	case errors.As(err, &refusal):
		return fmt.Errorf("player seal completion failed: %w; serve boot and start fail on it too", err)
	case errors.Is(err, syscall.EROFS):
		return fmt.Errorf("player seal completion failed: %w; the data directory is read-only: serve boot and start fail on it too", err)
	case errors.Is(err, fs.ErrPermission) && errors.As(err, &access):
		return fmt.Errorf("player seal completion failed: %w; %s: serve boot and start fail on it too when run as this user", err, access.remedy(goos))
	}
	return fmt.Errorf("player seal completion failed: %w", err)
}

// adoptionFailed is a backup's adoption under server.lock that failed for any
// reason but a lock another open holds: its own error, with the remedy a
// permission error's step tagged it with. Serve boot adopts too, so a
// permission error stops it there as well.
func adoptionFailed(err error) error {
	var access *accessError
	if errors.Is(err, fs.ErrPermission) && errors.As(err, &access) {
		return fmt.Errorf("player initialization failed: %w; %s: serve boot and start fail on it too when run as this user", err, access.remedy(runtime.GOOS))
	}
	return fmt.Errorf("player initialization failed: %w", err)
}

// unstartedPlayer recognizes a UUID-only upgrade, which can also be a
// main-era engine whose floor alone was lost. Adoption must jump, never zero.
func unstartedPlayer(dir string) (bool, error) {
	for _, name := range []string{engine.ReservationFileName, playerInitialized, "player-queue.json", playerFloorDiscarded} {
		present, err := playerEntry(dir, name)
		if err != nil || present {
			return false, err
		}
	}
	st, err := os.Lstat(filepath.Join(dir, config.PlayerUUIDFile))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, nil
	}
	_, err = config.ReadPlayerUUID(dir)
	return err == nil, nil
}

func readPlayerFloor(dir string) (engine.Reservation, bool, error) {
	present, err := playerEntry(dir, engine.ReservationFileName)
	if err != nil {
		return engine.Reservation{}, present, floorReadError(err)
	}
	if !present {
		return engine.Reservation{}, false, nil
	}
	r, err := engine.ReadReservation(filepath.Join(dir, engine.ReservationFileName))
	if err != nil {
		return r, true, floorReadError(err)
	}
	return r, true, nil
}

func floorReadError(err error) error {
	if kind := fsutil.NotAFileKind(err); kind != "" {
		return fmt.Errorf("player-ids.json is a %s, not a file: move it aside and restore the original floor, or run bridge reset-player --discard-floor: %w", kind, err)
	}
	return fmt.Errorf("read player-ids.json: %w; %s; or run bridge reset-player --discard-floor", err, playerReservationReadAdvice)
}

func playerUUIDReadError(err error) error {
	if kind := fsutil.NotAFileKind(err); kind != "" {
		return fmt.Errorf("player-uuid is a %s, not a file: move it aside: %w", kind, err)
	}
	if errors.Is(err, config.ErrNotOnePlayerUUID) {
		return fmt.Errorf("%w; run bridge reset-player", err)
	}
	return fmt.Errorf("%w; restore read access to player-uuid", err)
}

// keepInitializedMarker is in every floor-loss refusal beside a marker. The
// marker is the evidence that the floor existed: moved aside, a UUID beside
// it reads as the upgrade state, whose adoption can land below what the
// identity already handed out.
const keepInitializedMarker = "do not move player-initialized aside, which would let this box reissue IDs and tokens"

// playerFloorMissing is the floor-loss refusal; marked is whether
// player-initialized is there.
func playerFloorMissing(marked bool) error {
	if marked {
		return errors.New("player floor is missing; " + keepInitializedMarker + "; with the service stopped, run bridge reset-player --discard-floor")
	}
	return errors.New("player floor is missing; with the service stopped, run bridge reset-player --discard-floor")
}

// checkPlayerFloorLoss distinguishes a new box from lost local allocation state.
// A valid, unconsumed discard permits one fresh floor after UUID and queue are gone.
func checkPlayerFloorLoss(dir string, present bool) error {
	marked, valid, marker, err := playerMarkerState(dir, playerInitialized)
	if err != nil {
		return err
	}
	sealed, err := playerRestoresSealed(dir)
	if err != nil {
		return err
	}
	if present {
		return nil
	}
	id, err := playerEntry(dir, config.PlayerUUIDFile)
	if err != nil {
		return err
	}
	queue, err := playerEntry(dir, "player-queue.json")
	if err != nil {
		return err
	}
	if id && !queue && !marked && !sealed {
		unstarted, err := unstartedPlayer(dir)
		if err != nil {
			return err
		}
		if unstarted {
			return nil
		}
	}
	if id || queue || marked && !(valid && sealed && !marker.Minted) {
		return playerFloorMissing(marked)
	}
	return nil
}

// CheckPlayerStart is a player start's read-only preflight: serve boot's,
// once per boot, which covers the player serve starts then, and bind's. It
// is the one place that warns about a damaged player-initialized, once per
// call, and only beside a readable floor that names the current UUID and is
// not exhausted, where following the advice is safe (damagedMarkerNotice).
func CheckPlayerStart(dir string) error {
	notice, err := checkPlayerStart(dir)
	if err != nil {
		return err
	}
	warnPlayerMarker(notice)
	return nil
}

// checkPlayerStart is CheckPlayerStart without its warning: the minter and
// every other lifecycle operation preflight through it, and stay silent.
func checkPlayerStart(dir string) (markerNotice, error) {
	floor, present, err := readPlayerFloor(dir)
	if err != nil {
		return noMarkerNotice, err
	}
	idPresent, err := playerEntry(dir, config.PlayerUUIDFile)
	if err != nil {
		return noMarkerNotice, err
	}
	queue, err := playerEntry(dir, "player-queue.json")
	if err != nil {
		return noMarkerNotice, err
	}
	if queue {
		f, _, err := fsutil.OpenAsFile(filepath.Join(dir, "player-queue.json"))
		if err != nil {
			if kind := fsutil.NotAFileKind(err); kind != "" {
				return noMarkerNotice, fmt.Errorf("player-queue.json is a %s, not a file: move it aside: %w", kind, err)
			}
			return noMarkerNotice, fmt.Errorf("player-queue.json cannot be read: %w; restore read access", err)
		}
		_ = f.Close()
	}
	if idPresent {
		st, err := os.Lstat(filepath.Join(dir, config.PlayerUUIDFile))
		if err != nil {
			return noMarkerNotice, playerUUIDReadError(err)
		}
		if !st.Mode().IsRegular() {
			kind := fsutil.NotAFile(st.Mode())
			if kind == "" {
				kind = "symbolic link or non-regular entry"
			}
			advice := "bridge reset-player"
			if !present {
				advice = "bridge reset-player --discard-floor"
			}
			return noMarkerNotice, fmt.Errorf("player-uuid: %s is not a file: move it aside, then run %s", kind, advice)
		}
	}
	if err := checkPlayerFloorLoss(dir, present); err != nil {
		return noMarkerNotice, err
	}

	if floor.Exhausted() {
		return noMarkerNotice, fmt.Errorf("player counter floor is exhausted; %s", playerResetAdvice(false))
	}
	if !idPresent && queue {
		return noMarkerNotice, errors.New("player-uuid is missing beside a queue; run bridge reset-player")
	}
	if idPresent {
		id, err := config.ReadPlayerUUID(dir)
		if err != nil {
			return noMarkerNotice, playerUUIDReadError(err)
		}
		if present && floor.UUID != id {
			return noMarkerNotice, errors.New("player-ids.json does not name the current player-uuid; run bridge reset-player (the counter floor is kept)")
		}
	}
	if !idPresent || !present {
		return noMarkerNotice, nil
	}
	return damagedMarkerNotice(dir)
}

// EnsurePlayerUUID is the sole production minter. Floor, marker and UUID commit
// in that order, with the retained floor merged across every UUID the box runs.
// It logs nothing: a start's warning is its preflight's (CheckPlayerStart).
func EnsurePlayerUUID(dir string) (string, bool, error) { return ensurePlayerUUID(dir, rand.Reader) }

// ensurePlayerUUID is EnsurePlayerUUID whose adoption draws from random.
func ensurePlayerUUID(dir string, random io.Reader) (string, bool, error) {
	if _, err := completePlayerSeal(dir); err != nil {
		return "", false, err
	}
	if _, err := checkPlayerStart(dir); err != nil {
		return "", false, err
	}
	id, readErr := config.ReadPlayerUUID(dir)
	if readErr == nil {
		if unstarted, err := unstartedPlayer(dir); err != nil {
			return "", false, err
		} else if unstarted {
			// No old floor bounds this identity. Skip the lower half of counter
			// space, including reservations skipped at every restart. Restore's
			// smaller jump needs a known bound, which adoption does not have.
			// The draw precedes every write, so a failed draw leaves the
			// UUID-only state as it was.
			base := engine.Reservation{IDs: 1<<31 - uint32(restoreMargin), Tokens: 1<<31 - uint32(restoreMargin)}
			want, err := jumpedPlayerReservation(id, base, base, random)
			if err != nil {
				return "", false, err
			}
			if err := engine.WriteReservation(dir, filepath.Join(dir, engine.ReservationFileName), want); err != nil {
				return "", false, err
			}
		}
		if err := markPlayerMinted(dir); err != nil {
			return "", false, err
		}
		return id, false, nil
	}
	if !errors.Is(readErr, os.ErrNotExist) {
		return "", false, playerUUIDReadError(readErr)
	}
	u, err := uuid.NewRandom()
	if err != nil {
		return "", false, err
	}
	if err := fsutil.MkdirAll(dir, 0700); err != nil {
		return "", false, err
	}
	if err := engine.WriteReservation(dir, filepath.Join(dir, engine.ReservationFileName), engine.Reservation{UUID: u.String()}); err != nil {
		return "", false, err
	}
	if err := markPlayerMinted(dir); err != nil {
		return "", false, err
	}
	if err := config.WritePlayerUUIDFile(filepath.Join(dir, config.PlayerUUIDFile), u.String()); err != nil {
		return "", false, err
	}
	return u.String(), true, nil
}

// ResetPlayer clears queue and UUID while retaining the box's floor byte-for-byte.
// The caller holds the exclusive data-dir lock and excludes a running service.
func ResetPlayer(dir string) (bool, error) { return resetPlayer(dir, false, nil) }

// DiscardPlayerFloor seals identity restores before clearing the player and
// renaming its unknown or exhausted floor aside. A retry completes every step.
func DiscardPlayerFloor(dir string) (bool, error) { return resetPlayer(dir, true, nil) }

func resetPlayer(dir string, discard bool, after func(string) error) (bool, error) {
	step := func(name string) error {
		if after != nil {
			return after(name)
		}
		return nil
	}
	var floorPresent bool
	if !discard {
		if _, err := completePlayerSeal(dir); err != nil {
			if errors.Is(err, os.ErrPermission) {
				return false, fmt.Errorf("%w; restore read access to player state; or run bridge reset-player --discard-floor", err)
			}
			return false, err
		}
		_, present, err := readPlayerFloor(dir)
		if err != nil {
			return false, err
		}
		if err := checkPlayerFloorLoss(dir, present); err != nil {
			return false, err
		}
		if !present {
			if unstarted, err := unstartedPlayer(dir); err != nil {
				return false, err
			} else if unstarted {
				if _, _, err := EnsurePlayerUUID(dir); err != nil {
					return false, err
				}
				present = true
			}
		}
		floorPresent = present
	}
	// A UUID directory is never removed, even when empty. Reset does not read UUID bytes.
	for _, name := range []string{config.PlayerUUIDFile, "player-queue.json"} {
		st, err := os.Lstat(filepath.Join(dir, name))
		if err == nil && st.IsDir() {
			return false, fmt.Errorf("%s is a directory, not a file: move it aside", name)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if discard {
		if err := fsutil.MkdirAll(dir, 0700); err != nil {
			return false, err
		}
		// Seal both records, replacing a damaged one only while the other
		// already holds a durable seal: with the seal entry damaged,
		// player-initialized is sealed first, so a crash between the two
		// renames of a replacement never leaves the box with no seal record.
		order := []string{playerFloorDiscarded, playerInitialized}
		if present, valid, _, err := playerMarkerState(dir, playerFloorDiscarded); err != nil {
			return false, discardSealFailed(playerFloorDiscarded, err)
		} else if present && !valid {
			order = []string{playerInitialized, playerFloorDiscarded}
		}
		for _, name := range order {
			if err := sealPlayerMarker(dir, name); err != nil {
				return false, discardSealFailed(name, err)
			}
		}
		if err := step(playerFloorDiscarded); err != nil {
			return false, err
		}
	} else {
		if !floorPresent {
			return false, nil
		}
		if err := ensurePlayerMarker(dir, playerInitialized); err != nil {
			return false, err
		}
	}
	for _, name := range []string{"player-queue.json", config.PlayerUUIDFile} {
		// Probe a sibling to permit unlinking a dangling link or named pipe itself.
		barrier := filepath.Join(dir, ".player-reset-barrier")
		if err := atomicwrite.ProbeDurable(dir, barrier); err != nil {
			return false, err
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if err := atomicwrite.ProbeDurable(dir, barrier); err != nil {
			return false, err
		}
		if err := step(name); err != nil {
			return false, err
		}
	}
	if discard {
		path := filepath.Join(dir, engine.ReservationFileName)
		present, err := playerEntry(dir, engine.ReservationFileName)
		if err != nil {
			return false, err
		}
		if present {
			suffix, err := uuid.NewRandom()
			if err != nil {
				return false, err
			}
			if err := atomicwrite.RenameWithRetry(path, path+".discarded-"+suffix.String()); err != nil {
				return false, err
			}
		}
		if err := atomicwrite.ProbeDurable(dir, filepath.Join(dir, ".player-reset-barrier")); err != nil {
			return false, err
		}
		// Only a completed explicit discard opens the next one-shot exemption.
		if err := writePlayerMarker(dir, playerMarker{Version: 1, Sealed: true}); err != nil {
			return false, err
		}
		if err := step(engine.ReservationFileName); err != nil {
			return false, err
		}
	}
	return true, nil
}

// upgradeCapturedPlayer adopts a UUID-only upgrade under the same lock
// serve, bind and reset hold. The caller rereads the floor through its retry.
// Only a lock another open holds (fsutil.ErrLocked) makes it busy; any other
// failure to open or take the lock is adoptionFailed's, with its own error.
func upgradeCapturedPlayer(dir, captured string) error {
	unstarted, err := unstartedPlayer(dir)
	if err != nil || !unstarted {
		return err
	}
	f, err := openSealLock(dir)
	if err != nil {
		return adoptionFailed(err)
	}
	defer f.Close()
	if err := tryLock(f); err != nil {
		if errors.Is(err, fsutil.ErrLocked) {
			return fmt.Errorf("player initialization is busy; stop the service and run the backup again: %w", err)
		}
		return adoptionFailed(lockFileFailure(dir, err))
	}
	defer fsutil.Unlock(f)
	id, err := config.ReadPlayerUUID(dir)
	if err != nil || id != captured {
		return errors.New("player identity changed during backup; run the backup again")
	}
	_, _, err = EnsurePlayerUUID(dir)
	return err
}
