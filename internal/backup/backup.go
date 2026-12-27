// Package backup snapshots and restores the bridge's state directory.
//
// A snapshot bundles every file an operator would otherwise have to
// re-pair / re-scan to recover after corruption: the manifest SQLite
// database (`bridge.db`), the token store (`tokens.json`), the TLS
// material (`server.crt` + `server.key`), the live config
// (`bridge.yaml`), the public-mode console account (`adminauth.json`,
// when one exists), the Atlas harvest credential and sync cursor
// (`atlas-harvest.json`, when one is stored), and the player's identity
// (`player-uuid`, once the player has one: config.PlayerUUIDFile), plus
// its durable reservation floor (`player-ids.json`, restamped with the captured
// UUID, never the queue). The
// snapshot also writes a small `manifest.json`
// describing the bridge version and protocol version that produced it
// — Restore refuses incompatible snapshots so a future schema change
// doesn't get silently rolled back into.
//
// Snapshots are written to `<dataDir>/backups/<timestamp>/`. The
// directory and files are permissioned 0700 / 0600 because the bundle
// contains the TLS private key and token hashes — anyone with read
// access could impersonate the bridge or forge an authenticated
// request. Operators are warned about this on every backup.
//
// The manifest copy uses SQLite's `VACUUM INTO`, which produces a
// clean, atomic copy of a WAL-mode database without locking out the
// running bridge. Restoring the manifest db while the bridge is
// running is unsafe (the WAL would be inconsistent with the new
// main file), so `bridge restore` holds the exclusive data-dir lock and
// refuses a running serve. The confirmation prompt also accepts `--yes`.
// A restore reads its snapshot holding the lock of the folder that holds it,
// the one that folder's verifications and prunes take (holdSource), so no
// prune removes it, and no check that did not end holds it, as it is read.
//
// Run as root over an install another user owns (`sudo bridge backup`,
// and `sudo bridge restore`, the usual form with the service stopped),
// everything either writes keeps the install's owner: a new directory
// its parent's (fsutil.MkdirAll / fsutil.Mkdir), a copied or restored
// file the owner of what it replaces, or of its directory
// (fsutil.KeepOwner in copyFile and writeManifest), and the snapshot's
// database, which VACUUM INTO writes, the snapshot directory's
// (fsutil.Precreate). Before, a root snapshot was root's 0700, which the
// service's own prune could not remove, and a root restore left the
// config, the database, the token store and the TLS pair root's 0600,
// so the service could not start. The console account and the harvest
// state take that same write. Restore keeps the console account and
// signs its sessions out (adminauth.SignedOutFile) in that one write, and
// writes the player's identity through the identity file's own writer
// (config.WritePlayerUUIDFile), which keeps the owner the same way.
package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/adminauth"
	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/logging"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/player/dsdstate"
	"github.com/acoseac/1-bit-bridge/internal/player/engine"
	"github.com/acoseac/1-bit-bridge/internal/updater"
	"github.com/acoseac/1-bit-bridge/internal/version"
)

// Snapshot schema version. Bump on incompatible layout changes
// (e.g. new mandatory file, restructured manifest). Restore refuses
// snapshots newer than this constant. Version 1 remains readable. Version 2
// makes older restores refuse before they could restore a UUID without a jump.
const SchemaVersion = 2

// ManifestFile is the metadata file written into every snapshot dir.
const ManifestFile = "manifest.json"

// ManifestDBFileName is the on-disk basename for the SQLite manifest
// inside a backup directory. Three duplicates flagged by go:S1192;
// extracted so a future rename only happens once across Capture,
// captured-list emission, and Restore.
const ManifestDBFileName = "bridge.db"

// AdminAuthFileName is the public-mode console account. Snapshot copies
// the file as stored. Restore rewrites it so the account stays and its
// sessions do not (adminauth.SignedOutFile).
const AdminAuthFileName = "adminauth.json"

// AtlasHarvestFileName is the Atlas harvest credential and its sync
// cursor. Snapshot and restore copy it byte for byte. A missing file is
// skipped, the same way tokens.json is.
const AtlasHarvestFileName = "atlas-harvest.json"

// PlayerUUIDFileName is the player's identity (config.PlayerUUIDFile),
// which controllers know the player by. Snapshot copies it as stored, and a
// missing file is skipped: a box whose player was never enabled has none.
// Restore reads the copy by the player's own rule and writes it through the
// identity file's writer, so the box's player is the device it was (Restore).
const PlayerUUIDFileName = "player-uuid"

// PlayerDSDFileName is the player's DSD state (dsdstate.FileName, B728 B3):
// each DAC model's choice and what was heard on it. Snapshot copies it as
// stored, its bytes alone, never loading it through the state's store, whose
// load writes when the file is damaged; a missing file is skipped, as on
// every box before serve's player writes one. Restore installs what was
// chosen and heard and drops what was observed on the old box
// (dsdstate.WriteRestored), and a snapshot that holds none leaves the box's
// state as it is.
const PlayerDSDFileName = dsdstate.FileName

// BackupsDirName is the dir under `dataDir` that holds snapshots.
const BackupsDirName = "backups"

// timestampLayout is the snapshot dir name format. Windows-friendly
// (no colons) and lexicographically sortable.
const timestampLayout = "2006-01-02T15-04-05Z"

// orphanReapGrace is how old a manifest-less snapshot dir must be
// before ReapOrphans deletes it. Snapshot writes manifest.json LAST
// (after the DB VACUUM + file copies), so a dir legitimately has no
// manifest for the duration of an in-flight snapshot; the grace
// spares that window while still reclaiming a dir orphaned by a hard
// crash / power-loss (whose frozen mtime ages past the grace). One
// hour is enormous headroom — the manifest SQLite copy takes seconds
// even for a large library.
const orphanReapGrace = 1 * time.Hour

// Manifest is the metadata file written alongside each snapshot. It
// records what produced the snapshot and which files are inside —
// the file list lets Restore copy back exactly what was captured
// without over-restoring (e.g. don't try to restore `server.crt`
// from a snapshot that didn't include one).
type Manifest struct {
	SchemaVersion   int       `json:"schemaVersion"`
	BridgeVersion   string    `json:"bridgeVersion"`
	ProtocolVersion int       `json:"protocolVersion"`
	CreatedAt       time.Time `json:"createdAt"`
	Files           []string  `json:"files"`
	// PlayerFloorRequired records a writer that lists player-ids.json beside
	// every player UUID it captures, as this bridge's Snapshot does (a
	// player-uuid that holds no one UUID is copied alone, for restore to
	// refuse as it stands): restore refuses such a snapshot's UUID without its
	// floor, which only stripping leaves. A writer before reservation capture
	// recorded nothing, and BridgeVersion cannot tell the two apart (it is the
	// build's stamped version, the same 0.0.1 for every build from source).
	PlayerFloorRequired bool `json:"playerFloorRequired,omitempty"`
	// Baselines is each captured file's size and SHA-256, recorded as
	// Snapshot wrote it (backlog B653), in the order of Files; a snapshot
	// written before verification has none. A verification compares the
	// bundle against them and never replaces them.
	Baselines []Baseline `json:"baselines,omitempty"`
	// Verification is the snapshot's verification record (verify.go):
	// PENDING as Snapshot publishes it, then the verdicts a verification
	// writes. A snapshot written before verification has none, which a
	// reader reads as UNVERIFIED (readVerdict).
	Verification *Verification `json:"verification,omitempty"`
}

// Sources points at the live files that should be captured.
//
// Empty fields are skipped (with the exception of `DataDir`, which
// is required because it determines where the snapshot dir lands).
// Missing-on-disk files are also skipped silently — a freshly
// `bridge init`'d install hasn't pair'd anyone yet, so `tokens.json`
// may not exist.
type Sources struct {
	DataDir      string // required — where `<dataDir>/backups/<stamp>/` is created
	ManifestDB   string // typically `<dataDir>/bridge.db`
	TokensJSON   string // typically `<dataDir>/tokens.json`
	ServerCert   string // typically `<dataDir>/server.crt`
	ServerKey    string // typically `<dataDir>/server.key`
	BridgeYAML   string // path to the bridge config file
	AdminAuth    string // typically `<dataDir>/adminauth.json`; absent on a loopback install
	AtlasHarvest string // typically `<dataDir>/atlas-harvest.json`; absent until a harvest credential is stored
	PlayerUUID   string // typically `<dataDir>/player-uuid`; absent until the player has an identity
	PlayerDSD    string // typically `<dataDir>/player-dsd.json`; absent until serve's player writes its DSD state
}

// Targets points at where each restored file should land. Mirrors
// `Sources` field-for-field. Empty fields skip that file (so the
// caller can choose to exclude e.g. `bridge.yaml` if they want to
// keep the live config untouched).
type Targets struct {
	ManifestDB   string
	TokensJSON   string
	ServerCert   string
	ServerKey    string
	BridgeYAML   string
	AdminAuth    string
	AtlasHarvest string
	PlayerUUID   string
	// PlayerDSD is written in the data directory that holds it, which the
	// restore's caller holds the lock of (dsdstate.WriteRestored).
	PlayerDSD string
	// DataDir is the data directory the caller locked, as its config spells
	// it, and DataDirID the identity its path led to, sampled through a handle
	// before the lock (fsutil.DirIdentity): with them, a snapshot's
	// bridge.yaml the restore installs must select that directory
	// (lookUpDataDir, backlog B1167), a ManifestDB directly in it is replaced
	// through the directory itself, held open (promoteDatabase), and the new
	// backup epoch is written only while the path still leads there
	// (mintRestoredEpoch, backlog B1178). An empty DataDir skips all three, for a
	// caller that restores files one by one; bridge restore sets both.
	DataDir   string
	DataDirID os.FileInfo
}

// afterIdentityCopy is a test seam, nil in production: Snapshot calls it once
// it has copied the player's UUID into the snapshot and closed the source,
// before it reads that UUID's floor, so a test can change the box's identity
// in between, as a lifecycle operation could. A change made from the copy's
// own rename instead runs while the source is still open, which Windows
// refuses to remove from under it.
var afterIdentityCopy func()

// Snapshot is CaptureSnapshot whose caller owes the snapshot no
// verification: it lets the capture's ownership go, and removes its owner
// lock with it, so the PENDING it publishes reads by its age (readVerdict)
// and the prune keeps it no longer than any other. Every caller that
// verifies what it captures takes CaptureMakingRoom instead.
func Snapshot(ctx context.Context, src Sources) (string, error) {
	c, err := CaptureSnapshot(ctx, src)
	if err != nil {
		return "", err
	}
	c.Release()
	_ = os.Remove(filepath.Join(c.Dir, ownerLockName))
	return c.Dir, nil
}

// CaptureSnapshot captures every present file in `src` into a fresh
// timestamped directory under `<src.DataDir>/backups/`, and answers it as a
// Capture whose verification its caller owes: the snapshot's owner lock,
// taken right after the directory is made and before anything is copied
// into it, is held until FinishCapture has verified it, or Release gives it
// up (backlog B653's second round), so neither the prune nor the orphan
// sweep removes it meanwhile, in any process.
//
// The manifest it publishes records each captured file's size and SHA-256
// (Manifest.Baselines: the copies' as they stream, the database's by one
// read once VACUUM INTO has written it) and carries the bundle's
// verification record already PENDING (backlog B653), so no bundle is ever
// without one.
//
// `ctx` is forwarded to the SQLite VACUUM INTO step and read retries so the
// periodic ticker can cancel an in-flight snapshot on bridge shutdown. Pass
// `context.Background()` if you don't have a richer scope.
func CaptureSnapshot(ctx context.Context, src Sources) (*Capture, error) {
	var own *owner
	dst, err := captureInto(ctx, src, &own)
	if err != nil {
		own.release()
		return nil, err
	}
	return &Capture{Dir: dst, owner: own}, nil
}

// captureInto is the capture itself, its owner lock put in *own as soon as
// the directory is made.
func captureInto(ctx context.Context, src Sources, own **owner) (snapDir string, retErr error) {
	// A capture with no data dir is refused before it makes anything, the
	// database's directory and its lock file included.
	if src.DataDir == "" {
		return "", errors.New("backup: DataDir is required")
	}
	// The live database is opened as a store open opens it (VACUUM INTO's
	// source), so the capture holds the store's lifetime lock shared from
	// before it writes anything, the player seal's completion, the backups
	// folder and the snapshot's directory included, until its source has
	// closed, and asks the restore's journal under it (backlog B653 PR 2a;
	// its brief's review): a restore's hold refuses the capture
	// (manifest.ErrStoreRestoring), and so does an unfinished restore
	// (manifest.ErrRestoreIncomplete), so no snapshot without its database
	// is published. The database's directory is made first where it is not
	// there, never left unheld (holdLiveStore). Serve's ticker counts on
	// serve's own hold.
	if src.ManifestDB != "" {
		release, err := holdLiveStore(src.ManifestDB)
		if err != nil {
			return "", err
		}
		defer release()
	}
	if src.PlayerUUID != "" {
		if err := completeCapturedPlayerSeal(filepath.Dir(src.PlayerUUID)); err != nil {
			// Local repair is not part of a snapshot. The captured UUID/floor
			// pairing checks below still decide whether its identity is safe.
			// Only a busy lock defers the repair; any other failure is logged
			// as the failure it is, with the advice its cause supports.
			if errors.Is(err, errSealCompletionBusy) {
				logging.Component("backup").Warn("player seal completion deferred", "reason", err.Error())
			} else {
				logging.Component("backup").Warn("player seal completion failed", "reason", err.Error())
			}
		}
	}
	backupsRoot := filepath.Join(src.DataDir, BackupsDirName)
	if err := snapshotStep("backups", func() error { return mkdirBackups(backupsRoot, 0o700) }); err != nil {
		return "", fmt.Errorf("create backups root: %w", err)
	}
	var dst string
	if err := snapshotStep("folder", func() (err error) {
		dst, err = createUniqueSnapshotDir(backupsRoot, time.Now().UTC())
		return err
	}); err != nil {
		return "", fmt.Errorf("create snapshot dir: %w", err)
	}
	// Reap the partial dir on any failure past this point. A failed /
	// cancelled snapshot never wrote `manifest.json`, and `List` skips
	// manifest-less dirs — so without this cleanup the partial dir
	// (containing a full DB copy) would be invisible to Prune forever
	// and accumulate unbounded across failures. Its owner lock is let go
	// first: Windows removes no file a handle holds open. One that stays is
	// said after the failure, and no room is made beside it
	// (CaptureMakingRoom); the sweep takes it once it is orphanReapGrace old.
	defer func() {
		if retErr != nil {
			(*own).release()
			*own = nil
			if err := snapshotStep("remove", func() error { return os.RemoveAll(dst) }); err != nil {
				retErr = fmt.Errorf("%w; %w", retErr, &leftBehindError{err})
			}
		}
	}()
	// The snapshot is this capture's until its verification ends: owned
	// before anything is copied into it or its manifest is published.
	if err := snapshotStep("owner", func() (err error) {
		*own, err = takeOwner(dst)
		return err
	}); err != nil {
		return "", fmt.Errorf("own the snapshot: %w", err)
	}

	var captured []string
	// Each captured file's size and SHA-256 as it is written (backlog
	// B653), which a verification compares the bundle against.
	var baselines []Baseline
	if src.ManifestDB != "" {
		if _, err := os.Stat(src.ManifestDB); err == nil {
			out := filepath.Join(dst, ManifestDBFileName)
			if err := snapshotStep("database", func() error { return vacuumInto(ctx, src.ManifestDB, out) }); err != nil {
				return "", fmt.Errorf("vacuum manifest db: %w", err)
			}
			// SQLite wrote the copy, so its baseline is one read of it, now,
			// while the pages are fresh.
			b, err := baselineOf(ctx, out, ManifestDBFileName)
			if err != nil {
				return "", fmt.Errorf("read the database's copy back: %w", err)
			}
			captured, baselines = append(captured, ManifestDBFileName), append(baselines, b)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("stat manifest db: %w", err)
		}
	}

	for _, pair := range []struct {
		src, name string
	}{
		{src.TokensJSON, "tokens.json"},
		{src.ServerCert, "server.crt"},
		{src.ServerKey, "server.key"},
		{src.BridgeYAML, "bridge.yaml"},
		{src.AdminAuth, AdminAuthFileName},
		{src.AtlasHarvest, AtlasHarvestFileName},
		{src.PlayerUUID, PlayerUUIDFileName},
		{src.PlayerDSD, PlayerDSDFileName},
	} {
		if pair.src == "" {
			continue
		}
		err := atomicwrite.ReadWithRetryCtx(ctx, func() error {
			_, err := os.Stat(pair.src)
			return err
		})
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", fmt.Errorf("stat %s: %w", pair.name, err)
		}
		size, sum, err := copyFileHashed(ctx, pair.src, filepath.Join(dst, pair.name), 0o600)
		if err != nil {
			return "", fmt.Errorf("copy %s: %w", pair.name, err)
		}
		captured = append(captured, pair.name)
		baselines = append(baselines, Baseline{Name: pair.name, Size: size, SHA256: sum})
	}

	// Capture the UUID before its floor and require the same named identity.
	// A discard and mint between these reads must not pair old UUID/new floor.
	if slices.Contains(captured, PlayerUUIDFileName) {
		if afterIdentityCopy != nil {
			afterIdentityCopy()
		}
		var id string
		idErr := atomicwrite.ReadWithRetryCtx(ctx, func() error {
			var err error
			id, err = config.ReadPlayerUUIDFile(filepath.Join(dst, PlayerUUIDFileName))
			return err
		})
		if idErr != nil && !errors.Is(idErr, config.ErrNotOnePlayerUUID) {
			return "", fmt.Errorf("backup: read captured %s: %w", PlayerUUIDFileName, idErr)
		}
		var mark engine.Reservation
		readFloor := func() error {
			return atomicwrite.ReadWithRetryCtx(ctx, func() error {
				var err error
				mark, err = engine.ReadReservation(filepath.Join(filepath.Dir(src.PlayerUUID), engine.ReservationFileName))
				return err
			})
		}
		err := readFloor()
		if errors.Is(err, os.ErrNotExist) {
			if idErr == nil {
				if upgradeErr := upgradeCapturedPlayer(filepath.Dir(src.PlayerUUID), id); upgradeErr != nil {
					return "", fmt.Errorf("backup: %w", upgradeErr)
				}
				err = readFloor()
			}
			if errors.Is(err, os.ErrNotExist) {
				if _, statErr := os.Lstat(src.PlayerUUID); errors.Is(statErr, os.ErrNotExist) {
					return "", fmt.Errorf("backup: player UUID vanished during capture; run the backup again: %w", err)
				} else if statErr != nil {
					return "", fmt.Errorf("backup: check player-uuid: %w", statErr)
				}
				advice := playerResetAdvice(false)
				if marked, err := playerEntry(filepath.Dir(src.PlayerUUID), playerInitialized); err != nil || marked {
					advice = keepInitializedMarker + "; " + advice
				}
				return "", fmt.Errorf("backup: player floor is missing; %s", advice)
			}
		}
		if err != nil {
			if errors.Is(err, atomicwrite.ErrReadBusy) {
				return "", fmt.Errorf("backup: read %s: %w; retry the backup", engine.ReservationFileName, err)
			}
			var pathErr *os.PathError
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pathErr) {
				return "", fmt.Errorf("backup: read %s: %w", engine.ReservationFileName, err)
			}
			// Only a file read successfully but refused as data justifies
			// giving up the identity. A failed read establishes no damage.
			return "", fmt.Errorf("backup: read %s: %w; %s", engine.ReservationFileName, err, playerResetAdvice(false))
		}
		if idErr == nil {
			if mark.UUID != id {
				return "", errors.New("backup: player identity changed or the floor does not name the captured UUID; run bridge reset-player before backing up again")
			}
			mark.Version, mark.UUID = 2, id
			data, err := json.Marshal(mark)
			if err != nil {
				return "", err
			}
			size, sum, err := writeSnapshotFile("floor", filepath.Join(dst, engine.ReservationFileName), bytes.NewReader(data), 0o600)
			if err != nil {
				return "", err
			}
			captured = append(captured, engine.ReservationFileName)
			baselines = append(baselines, Baseline{Name: engine.ReservationFileName, Size: size, SHA256: sum})
		}
	}

	// Every captured player UUID above travels with its floor, or the
	// snapshot was refused: the manifest says so to restore. The manifest is
	// published with its verification record already PENDING, so no bundle
	// is ever without one (backlog B653).
	now := time.Now().UTC()
	m := Manifest{
		SchemaVersion:       SchemaVersion,
		BridgeVersion:       version.ServerVersion,
		ProtocolVersion:     version.ProtocolVersion,
		CreatedAt:           now,
		Files:               captured,
		PlayerFloorRequired: true,
		Baselines:           baselines,
		Verification:        pendingRecord(now, slices.Contains(captured, ManifestDBFileName), filepath.Base(dst)),
	}
	if err := snapshotStep("manifest", func() error { return writeManifest(filepath.Join(dst, ManifestFile), m) }); err != nil {
		return "", fmt.Errorf("write snapshot manifest: %w", err)
	}
	return dst, nil
}

// mkdirBackups is fsutil.MkdirAll, a capture's making of the backups folder
// where there is none yet, and a test's stand-in for a volume with no room for
// it (SetMkdirBackupsForTest).
var mkdirBackups = fsutil.MkdirAll

// snapshotStep runs do, a step of a capture that makes the backups folder or
// its snapshot's own in it, writes a file in that one or removes it, under the
// name a test stands a failure in for it by (captureFault), and marks its
// failure as one met there (snapshotWriteError).
func snapshotStep(step string, do func() error) error {
	var err error
	if captureFault != nil {
		err = captureFault(step)
	}
	if err == nil {
		err = do()
	}
	if err != nil {
		return &snapshotWriteError{err}
	}
	return nil
}

// writeSnapshotFile is writeFromHashed of a file in a snapshot's own folder,
// as the capture's step named (snapshotStep), a failure to read r answered as
// it is.
func writeSnapshotFile(step, dstPath string, r io.Reader, mode os.FileMode) (size int64, sum string, err error) {
	src := &sourceReads{r: r}
	err = snapshotStep(step, func() (err error) {
		size, sum, err = writeFromHashed(dstPath, src, mode)
		return err
	})
	if src.err != nil {
		return 0, "", src.err
	}
	return size, sum, err
}

// Restore copies files from a snapshot directory back into place.
// The caller is responsible for stopping the running bridge first
// — restoring the manifest db while serve is up will leave the
// WAL inconsistent with the new main file (the running connection
// is unaware of the swap).
//
// Per-file copies are atomic (temp + rename); if any copy fails the
// previously-restored files are NOT rolled back, but each individual
// target stays internally consistent. In practice the whole-dir
// snapshot was atomic (created in one Snapshot call) so a partial
// restore is the most useful failure mode anyway. The console account is
// the exception: it is rewritten, not copied, and one that does not parse
// fails the restore before any file is written (signedOutAdminAuth). So is
// the player's identity: it is written through the identity file's writer
// (config.WritePlayerUUIDFile), and a copy that does not hold one UUID
// fails the restore before any file is written (snapshotPlayerUUID).
//
// The snapshot's identity wins over the one the box has. A restore makes
// the box the bridge the snapshot was taken from, its database, tokens, TLS
// pair and config included, and that bridge's player is the device its
// controllers know by that UUID: keeping the box's would put a new player
// beside a restored bridge. A snapshot that holds none (taken before the
// file was in the bundle, or of a box whose player had none) leaves the
// box's identity as it is.
// A restored identity first gets a merged, durable reservation, past both
// the snapshot's and the live counters by 2^24 plus one random 24-bit draw.
// The snapshot reservation is only an input, never copied to the live path.
// A snapshot that lists no floor and holds none counts as 2^31 + 2^24, the
// adoption ceiling, when an older writer made it, and is refused when this
// bridge did (floorlessSnapshotBound). One that holds a floor its manifest
// does not list has a damaged manifest, and is refused (unlistedFloorError).
func Restore(snapshotDir string, dst Targets) error {
	return RestoreWithOptions(snapshotDir, dst, RestoreOptions{})
}

// RestoreWithOptions restores with an optional warning sink and random source.
// Like Restore, its caller must hold the data directory's exclusive lock.
//
// First it takes the store's lifetime lock exclusively (holdRestoredStore,
// backlog B653 PR 2a), the database's directory made where it is not there
// and the lock's file in it, the only things it makes before the source's
// lock, and under that hold asks the restore's journal: an unfinished
// restore of the database refuses it (manifest.ErrRestoreIncomplete) before
// it looks at its snapshot. A restore refused at any step before its first
// write leaves the destination as it was but for those two, where it made
// them, and the install marker's lock file, where it took that lock and
// found none, and the staging file a read its stop gave up was writing
// (backlog B927), unless that read returns. Then, before it touches anything
// else of the
// destination, it takes the lock of the folder that holds the snapshot, the
// one every verification, claim and prune of that folder takes (holdSource,
// backlog B826), and holds it until it returns: so no prune removes the
// snapshot under it, and a snapshot that a verification given up still
// holds, here or in another process, is refused (ErrCheckStillRunning), as is
// one whose folder another holder keeps past the restore's wait
// (ErrBackupsBusy, RestoreOptions.LockWait) and one in a folder where no lock
// can be had (ErrBackupsUnlocked), nothing restored. Under that lock it reads
// the snapshot's manifest, a snapshot that is no longer there refused
// (ErrSnapshotGone), and, where it replaces the database, takes the install
// marker's lock and makes its admission under it (holdRestoreMarker), holding
// that lock through its record and the database's copy, and letting it go
// right after the copy, before the epoch's open (backlog B653 PR 2a's third
// round). It mints the restored database's backup epoch once it has let
// bridge.yaml's lock go, under the store's hold, on every return after the
// copy, a late refusal's included (its fourth round: mintRestoredEpoch, its
// error joined to the restore's). Where its caller gives the data directory's
// identity too (Targets.DataDirID), the epoch is written only while the path
// still leads to the directory the restore was started on, and a database
// directly in that directory is replaced, and the files beside it removed, only
// there (promoteDatabase; backlog B1178). It completes a player seal the destination
// left incomplete only once every refusal before its first write has passed,
// the config's checks and the marker's record included, wherever it has a
// player target. Where its caller names the data directory it locked
// (Targets.DataDir), a bridge.yaml it installs must select the one sampled,
// looked up as its last read on a worker its caller waits for within ctx and
// its wait, and refused,
// nothing restored, after the config's and the snapshot's last checks and
// before the marker's record and the seal (lookUpDataDir, B1167). It reads the
// snapshot where it resolves, in the folder whose
// lock it holds. The data directory's lock, its caller's, comes first, the
// store's lifetime lock next, the snapshot's folder's after it, then the
// install marker's, and bridge.yaml's last.
//
// A restore that writes bridge.yaml, or whose caller read the config to work
// out the targets (RestoreOptions.ConfigAsRead), takes the config file's lock
// too (config.LockFile, backlog B506), inside the data dir's, the order every
// command that takes both keeps, and before it writes any file, holding it
// to the end: so a writer that takes turns at the config (a library add, an
// init) waits for the whole restore and then reads the restored file, and a
// config another writer holds refuses the restore with nothing restored,
// never half of it. Before it stages a copy, and again once it has read the
// snapshot (all of it before its first write, backlog B927), it compares
// the config with the bytes its caller read (whose data
// dir and TLS pair the targets came from) and with what the turn found, read
// again (configStillAsRead): a config changed since, while the caller asked
// for confirmation or after the turn's own read, or one whose name a link
// repointed since opens another file (config.ErrNameMoved), refuses the
// restore with nothing restored. The snapshot's bridge.yaml is written in
// that turn (FileLock.SaveBytes), where the config file is, and only over the
// file the turn found while the name still opens it: one an edit (or, where
// the filesystem keeps no locks, any writer) changed while the files before
// it were copied, or a name repointed meanwhile, is left as it is, and the
// restore says which files it restored and that running it again finishes it
// (partialRestoreError).
//
// What it says names the snapshot as it was given it, snapshotDir, which for
// bridge restore is its argument cleaned (CleanSnapshotPath), and never as it
// resolves, which it reads (backlog B826's third round: Windows' 8.3 temporary
// folder, a link).
func RestoreWithOptions(snapshotDir string, dst Targets, opts RestoreOptions) (err error) {
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	wait := opts.LockWait
	if wait == 0 {
		wait = VerifyCmdLockWait
	}
	// The store's lifetime lock, exclusively, before anything else (backlog
	// B653 PR 2a; its brief's review): bridge restore holds it from before
	// its prompt, and is counted on here; any other caller takes it here. A
	// command that has the database open refuses the restore, nothing
	// restored (manifest.ErrStoreHeld), and so does storage that grants no
	// lock, and, asked under the hold before the snapshot is looked at, an
	// unfinished restore of the database (its journal, B653 PR 2b's): the
	// full restore never writes over a database restore that did not finish.
	storeHold, err := holdRestoredStore(dst.ManifestDB)
	if err != nil {
		return err
	}
	defer storeHold.Release()
	src, err := holdSource(ctx, snapshotDir, wait)
	if err != nil {
		return err
	}
	// Its unlock can wait on the folder's filesystem: bounded, the folder
	// marked in this process past the bound until the unlock has ended.
	defer src.letGo()
	// The snapshot is read where it resolves, in the folder whose lock is
	// held (snap); what the restore answers names it as it was given.
	defer func() { err = src.asGiven(err) }()
	snap, m := src.snap, src.m
	if opts.sourceHeld != nil {
		opts.sourceHeld()
	}
	// The install marker is asked before anything of the destination but the
	// store's lifetime lock is made: a snapshot this version would migrate
	// while the install is held (restoreMigrationHeld), and, where the restore
	// replaces the database, the restore's hold of the marker's lock and its
	// admission under it (holdRestoreMarker: a lock that cannot be held, a
	// veto, a hold, this version the one an armed install replaces), taken
	// before the config file's lock and held until the database is replaced,
	// so no install is armed between the admission, the record and the
	// replacement (backlog B653 PR 2a's third round). Let go at the latest as
	// the restore returns.
	var seen bool
	if err := restoreMigrationHeld(ctx, snap, dst.ManifestDB, m.Files, &seen); err != nil {
		return err
	}
	replaces, err := restoreReplacesDatabase(ctx, snap, dst.ManifestDB, m.Files)
	if err != nil {
		return err
	}
	// The version's read and the stat agree, or the database changed between them.
	if seen != replaces {
		return fmt.Errorf("restore %s: the snapshot's database changed during the restore; nothing was restored", ManifestDBFileName)
	}
	var marker *updater.RestoreHold
	if replaces {
		if marker, err = holdRestoreMarker(dst.ManifestDB); err != nil {
			return err
		}
		defer marker.Release()
	}
	// A seal whose write landed and whose directory barrier then failed (sealNote,
	// set below) is said beside the error of every return after it, the mint's too.
	var sealNote *sealSyncFailed
	defer func() {
		if err != nil && sealNote != nil {
			sealNote.err, err = err, sealNote
		}
	}()
	// The restored database's backup epoch is minted on every return once the
	// database is replaced (dbReplaced), after bridge.yaml's lock is let go
	// (deferred before its unlock, it runs after it) and before the store's
	// hold is: the epoch's open takes the install marker's lock again where a
	// step is pending, and a writer that takes that lock and then bridge.yaml's
	// would wait on the restore while the restore waited on it (backlog B653
	// PR 2a's fourth round). Its error is joined to the restore's.
	var dbReplaced string
	defer func() {
		if dbReplaced == "" {
			return
		}
		if mintErr := mintRestoredEpoch(dbReplaced, dst, opts); mintErr != nil {
			err = errors.Join(err, mintErr)
		}
	}()
	var configTurn *config.FileLock
	if dst.BridgeYAML != "" && (slices.Contains(m.Files, "bridge.yaml") || opts.ConfigAsRead != nil) {
		l, err := config.LockFile(dst.BridgeYAML)
		if err != nil {
			return err
		}
		defer l.Unlock()
		configTurn = l
	}

	// Pair the manifest's file list with the caller's targets.
	// Files in the snapshot but unmapped by the caller are skipped
	// (caller chose to exclude); files mapped but missing from the
	// snapshot are skipped silently (the snapshot just didn't
	// capture that one).
	mapping := map[string]string{
		ManifestDBFileName:   dst.ManifestDB,
		"tokens.json":        dst.TokensJSON,
		"server.crt":         dst.ServerCert,
		"server.key":         dst.ServerKey,
		"bridge.yaml":        dst.BridgeYAML,
		AdminAuthFileName:    dst.AdminAuth,
		AtlasHarvestFileName: dst.AtlasHarvest,
		PlayerUUIDFileName:   dst.PlayerUUID,
	}
	// Sign the console account out before the loop. The manifest lists it
	// after bridge.db, the token store, the TLS pair and bridge.yaml, so a
	// check made when the loop reached it came after those were replaced,
	// and an account that does not parse left a half-restored install
	// (CodeRabbit on PR #1200).
	var account []byte
	if dst.AdminAuth != "" && slices.Contains(m.Files, AdminAuthFileName) {
		account, err = readFirst(ctx, snap, "read", AdminAuthFileName, func(func(string)) ([]byte, error) {
			out, _, err := signedOutAdminAuth(filepath.Join(snap, AdminAuthFileName))
			return out, err
		}, nil)
		if err != nil {
			return err
		}
	}
	accountRead := account != nil
	// The player's identity is read before the loop for the same reason:
	// the manifest lists it last.
	var playerUUID string
	if dst.PlayerUUID != "" && slices.Contains(m.Files, PlayerUUIDFileName) {
		playerUUID, err = readFirst(ctx, snap, "read", PlayerUUIDFileName, func(func(string)) (string, error) {
			id, _, err := snapshotPlayerUUID(filepath.Join(snap, PlayerUUIDFileName))
			return id, err
		}, nil)
		if err != nil {
			return err
		}
	}
	playerUUIDRead := playerUUID != ""
	// The player's DSD state is read before the loop as well, and written
	// before it, after the identity: so a state the box cannot write durably
	// (no directory barrier, as on Windows, or a data directory on storage
	// that does not outlive a reboot) refuses before the database, the token
	// store, the TLS pair and the config are replaced, as the identity's
	// reservation does.
	var dsdState []byte
	dsdStateRead := false
	if dst.PlayerDSD != "" && slices.Contains(m.Files, PlayerDSDFileName) {
		data, err := readFileFirst(ctx, snap, PlayerDSDFileName)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return err
		default:
			dsdState, dsdStateRead = data, true
		}
	}
	// Compared before any copy is staged, and after the last read (B927).
	if configTurn != nil {
		if err := configStillAsRead(configTurn, opts.ConfigAsRead); err != nil {
			return err
		}
	}
	// Where no directory can be synced (Windows), none of the player's files
	// can be written durably, and each is written durably or not at all, so a
	// snapshot holding them is refused here, before anything is written: the
	// DSD state as the identity is (backlog B745, the owner's decision). The
	// refusal names every one of them the snapshot holds and the way through;
	// the identity's own writer refused with no way named. A Linux box's
	// snapshot holds both once its player has run.
	if (playerUUIDRead || dsdStateRead) && !atomicwrite.HasDirectoryBarrier() {
		return playerFilesNeedABarrier(m, playerUUIDRead, dsdStateRead)
	}
	// The reservation's snapshot half and its bound, whose refusals so come
	// before the record and the seal's completion, nothing written.
	var floor engine.Reservation
	if playerUUIDRead {
		floor, err = readFirst(ctx, snap, "read", engine.ReservationFileName, func(func(string)) (engine.Reservation, error) {
			r, _, err := snapshotReservationFloor(snap, playerUUID, m)
			return r, err
		}, nil)
		if err == nil {
			floor, err = floorlessSnapshotBound(floor, slices.Contains(m.Files, engine.ReservationFileName), m)
		}
		if err != nil {
			return err
		}
	}
	// Each file the loop writes stat'ed (bridge.db's by the admission), one
	// not there skipped; bridge.yaml's bytes read; every other copy staged
	// beside its target, removed on a return before its rename.
	present := map[string]bool{ManifestDBFileName: replaces}
	var configData []byte
	staged := map[string]string{}
	defer func() {
		for _, tmp := range staged {
			_ = os.Remove(tmp)
		}
	}()
	for _, name := range m.Files {
		if name != ManifestDBFileName && name != PlayerUUIDFileName && mapping[name] != "" {
			err := statFirst(ctx, snap, name)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			present[name] = err == nil
		}
		srcPath, target := filepath.Join(snap, name), mapping[name]
		switch {
		case !present[name] || name == AdminAuthFileName || staged[name] != "":
		case name == "bridge.yaml":
			configData, err = readFileFirst(ctx, snap, name)
		default:
			var tmp string
			if tmp, err = readFirst(ctx, snap, "stage", name, func(created func(string)) (string, error) {
				return stageCopy(ctx, srcPath, target, "stage "+name, 0o600, created, func(n int64, sum string) error { return m.copyFault(name, n, sum) })
			}, func(tmp string) { _ = os.Remove(tmp) }); err == nil {
				staged[name] = tmp
			}
		}
		if err != nil {
			return err
		}
	}
	// The data directory the snapshot's bridge.yaml selects, looked up as
	// the restore's last read and decided on below (backlog B1167).
	dataDirErr := lookUpDataDir(ctx, wait, snap, dst, present["bridge.yaml"], configData)
	// The last read has answered: the restore runs to its end from here.
	if opts.beforeWrites != nil {
		opts.beforeWrites()
	}
	if configTurn != nil {
		if err := configStillAsRead(configTurn, opts.ConfigAsRead); err != nil {
			return err
		}
	}
	// An account its read missed and its stat found: refused before any write.
	if present[AdminAuthFileName] && !accountRead {
		return fmt.Errorf("restore %s: the snapshot changed during the restore; nothing was restored", AdminAuthFileName)
	}
	// A bridge.yaml that would not select the locked data directory, or whose
	// lookup did not answer, is refused once every check of the config and the
	// snapshot has passed, before the marker's record and any write.
	if dataDirErr != nil {
		return dataDirErr
	}
	// The store change recorded in an armed install, whatever the snapshot's
	// version, under the hold its admission took, once every check of the
	// config and the snapshot has passed and before the restore's first write,
	// wherever the restore replaces the database (backlog B653 PR 2a: a
	// ladder-top snapshot records nothing at the epoch's open).
	var recorded, sealed bool // what this restore wrote, for a refusal at the database's promotion to name
	if marker != nil {
		var err error
		if recorded, err = recordRestoredStore(marker); err != nil {
			return err
		}
	}
	// The player seal the destination left incomplete is completed only now,
	// once every refusal before the first write has passed, the record
	// included: completed wherever the restore has a player target, whether
	// or not it replaces the database or restores an identity, and its
	// failure refuses only a restore of an identity, below (backlog B653 PR
	// 2a's third round: completed before the record, a refusal of the record
	// left it written).
	var completionErr error
	if dst.PlayerUUID != "" {
		sealed, completionErr = completePlayerSeal(filepath.Dir(dst.PlayerUUID))
	}
	// The note above, where no identity is restored (one that is refuses at once).
	if sealed && completionErr != nil && !playerUUIDRead {
		sealNote = &sealSyncFailed{sync: completionErr}
	}
	// restored names what has been written, for a refusal at bridge.yaml's
	// own write to say.
	var restored []string
	if playerUUIDRead {
		if completionErr != nil {
			return completionErr
		}
		if err := restorePlayerReservation(dst.PlayerUUID, playerUUID, floor, m, opts); err != nil {
			return err
		}
		// A replacement identity must never expose this box's old entries,
		// including the UUID-less queue format on development boxes.
		discarded, err := discardReplacedPlayerQueue(dst.PlayerUUID, playerUUID)
		if err != nil {
			return err
		}
		// This comes after the reservation and before all other identity
		// files, regardless of their order in the manifest. A failed restore
		// may leave a raised floor; nothing rolls it back.
		if err := config.WritePlayerUUIDFile(dst.PlayerUUID, playerUUID); err != nil {
			return fmt.Errorf("restore %s: %w", PlayerUUIDFileName, err)
		}
		// Said only of a queue the restore removed: the box's own identity
		// keeps its queue, and a box with none had none to let go.
		if discarded {
			restored = append(restored, PlayerUUIDFileName+" (with the player's reservation, and its queue let go)")
		} else {
			restored = append(restored, PlayerUUIDFileName+" (with the player's reservation)")
		}
	}
	if dsdStateRead {
		if err := restorePlayerDSD(dst.PlayerDSD, dsdState, restored); err != nil {
			return err
		}
		restored = append(restored, PlayerDSDFileName)
	}
	for i, name := range m.Files {
		// The reservation is an input only, never a copied snapshot file; the
		// identity and the DSD state were written before the loop.
		if name == PlayerUUIDFileName || name == engine.ReservationFileName || name == PlayerDSDFileName {
			continue
		}
		target, ok := mapping[name]
		if !ok || target == "" || !present[name] {
			continue
		}
		if name == "bridge.yaml" {
			// Written in the restore's turn of the config file's lock, as
			// the config's writer: staged beside the file as its name
			// resolves, given the replaced file's owner, and renamed in
			// only over the file the turn found (FileLock.SaveBytes),
			// 0600 as every restored file is.
			if opts.beforeConfig != nil {
				opts.beforeConfig()
			}
			err := configTurn.SaveBytes(configData)
			if configMovedOn(err) {
				return &partialRestoreError{path: dst.BridgeYAML, restored: restored,
					unrestored: unrestoredFrom(m.Files[i:], mapping), err: err}
			}
			if err != nil {
				return fmt.Errorf("restore %s: %w", name, err)
			}
			restored = append(restored, name)
			continue
		}
		// Restore at 0o600 across the board — the snapshot bundle was
		// stored that way, and bridge.yaml may carry sensitive data
		// (paths, future secrets). Maintaining 0o600 on the live file
		// matches what `Snapshot` writes back into the bundle and what
		// `config.Save` would land if the operator hand-edited via
		// the admin console.
		var mode os.FileMode = 0o600
		if err := fsutil.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return fmt.Errorf("create dir for %s: %w", name, err)
		}
		if name == AdminAuthFileName {
			// One write of the account signed out before the loop. copyFile
			// would land the live sessions, and a second write to strip
			// them would hand the file to its owner twice.
			// One its read missed was refused before the record (B927).
			if err := writeFrom(target, bytes.NewReader(account), mode); err != nil {
				return fmt.Errorf("restore %s: %w", AdminAuthFileName, err)
			}
			restored = append(restored, name)
			continue
		}
		if _, ok := staged[name]; !ok {
			continue
		}
		if name == ManifestDBFileName {
			// Once the snapshot's database is staged whole (B927: a read of it that
			// fails leaves the database in place as it was), promoteDatabase settles a
			// healthy database in place, an unfinished write in its -journal undone and
			// what its -wal holds written into it, leaves one SQLite calls damaged
			// unsettled, removes the -wal, -shm and -journal beside either, and syncs
			// the directory where the platform can sync one; only then is the
			// snapshot's renamed over it. A rename that fails leaves the settled
			// database in place with what it committed, the damaged database
			// unsettled with its sidecars removed, or, where there was none, no
			// database, and the restore can run again; so does a crash after the
			// removals and a directory sync that succeeded, before the rename. Where
			// the platform syncs no directory (atomicwrite.ErrNoDirectoryBarrier),
			// whether the removals outlast a crash before the rename is not
			// established. A refusal there renames nothing, and names what this
			// restore wrote before it. The restore holds the store's lifetime lock
			// exclusively, so nothing else writes the database meanwhile. Given the
			// identity of a data directory it is directly in, the promotion takes its
			// copy out of staged and works in that directory, held open (B1178).
			if err := promoteDatabase(staged, target, dst, opts); err != nil {
				return &promotionRefusal{restored: restored, unrestored: unrestoredFrom(m.Files[i:], mapping),
					recorded: recorded, sealed: sealed, err: err}
			}
		} else if err := atomicwrite.RenameWithRetry(staged[name], target); err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
		delete(staged, name)
		if name == ManifestDBFileName {
			// The database is replaced: its epoch is owed (dbReplaced), and the
			// install marker's lock goes now, before the epoch's open, which
			// takes it again where a step is pending (disarmBeforeMigrating).
			// An install armed from here on finds this version's store in
			// place, and the open records as every migrating open does:
			// nothing at the ladder's top, nothing for this version's own
			// steps where it is the install's previous version (backlog B653
			// PR 2a's third round).
			dbReplaced = target
			marker.Release()
			if opts.afterDatabaseCopy != nil {
				opts.afterDatabaseCopy()
			}
		}
		restored = append(restored, name)
	}
	return nil
}

// mintRestoredEpoch mints the backup epoch of the database a restore put at
// target: a restored library is a new backup generation. Minting after the
// copy, then dropping the WAL the mint left, keeps the epoch in the main
// file. Only where the mint's checkpoint completed (backlog B653 PR 2a): a
// checkpoint that did not leaves the epoch, and any migration step the open
// ran, in the WAL, which is kept for the next open to replay, and said; any
// other error keeps it too. Given the data directory's identity (dst.DataDir and
// DataDirID), it opens and removes nothing once the path no longer leads there,
// since the database at target is another directory's then, and says that the
// restored one got no new epoch (backlog B1178). What it opens and removes after
// that comparison, it reaches by path.
func mintRestoredEpoch(target string, dst Targets, opts RestoreOptions) error {
	if dst.DataDir != "" && dst.DataDirID != nil {
		if err := fsutil.DirStillIs(dst.DataDir, dst.DataDirID); err != nil {
			return fmt.Errorf("the snapshot's database is in place, but %s, so the new backup epoch was not written: %w", dataDirMoved(err), err)
		}
	}
	switch err := manifest.ResetBackupEpoch(target); {
	case errors.Is(err, manifest.ErrEpochCheckpointBusy):
		warnRestore(opts, fmt.Sprintf("restore: wrote %s, but its new backup epoch is still in its WAL (%s): "+
			"the next open replays it, so leave %s and %s beside it", ManifestDBFileName, filepath.Base(target)+"-wal",
			filepath.Base(target)+"-wal", filepath.Base(target)+"-shm"))
		return nil
	case err != nil:
		return fmt.Errorf("mint backup epoch: %w", err)
	}
	for _, sidecar := range []string{target + "-wal", target + "-shm"} {
		if err := os.Remove(sidecar); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove epoch sidecar %s: %w", sidecar, err)
		}
	}
	return nil
}

// restoreMigrationHeld refuses, before the restore's first write, a snapshot
// whose store this version would migrate where a command may not migrate it
// (backlog B660's second round): the restored database is opened at once to
// mint its backup epoch (manifest.ResetBackupEpoch), an open that migrates a
// store from behind the ladder's top, and while the install awaits its
// confirmation after a start that did not end cleanly, that open refuses
// (updater.MigrationHeld), which past the database's copy would leave the
// restore half done. It sets *seen once it reads a version: a database the
// snapshot does not hold has none, and any other failure to read one refuses
// the restore. The snapshot's user_version is read through the snapshot
// reader (snapshotUserVersion), never manifest.PendingMigrations, the live
// database's reader, whose hold of the store's lifetime lock would make its
// lock file in the snapshot (backlog B653 PR 2a). The record every restore
// of the database makes after it (recordRestoredStore) refuses under the
// same hold whatever the snapshot's version; this refusal's words name the
// migration. Its read of the version is given up on a stop (readFirst,
// backlog B927), a refusal, never read as no migration pending.
func restoreMigrationHeld(ctx context.Context, snapshotDir, dbTarget string, files []string, seen *bool) error {
	if dbTarget == "" || !slices.Contains(files, ManifestDBFileName) {
		return nil
	}
	current, err := readFirst(ctx, snapshotDir, "version", ManifestDBFileName, func(func(string)) (*int, error) {
		v, err := snapshotUserVersion(ctx, filepath.Join(snapshotDir, ManifestDBFileName))
		if fsutil.NotThere(err) {
			return nil, nil
		} else if err != nil {
			return nil, fmt.Errorf("read the version of the snapshot's %s: %w; nothing was restored", ManifestDBFileName, err)
		}
		return &v, nil
	}, nil)
	if err != nil || current == nil {
		return err
	}
	*seen = true
	pending := manifest.PendingFrom(*current)
	if pending == 0 {
		return nil
	}
	dataDir := filepath.Dir(dbTarget)
	st, err := updater.LoadState(dataDir)
	if err != nil {
		return nil
	}
	if why := updater.MigrationHeldIn(dataDir, st, version.ServerVersion); why != "" {
		return fmt.Errorf("the snapshot's store is %d migration(s) behind this version, which the restore would run, and %w: %s; "+
			"nothing was restored", pending, updater.ErrMigrationHeld, why)
	}
	return nil
}

// configStillAsRead answers nil while the config file whose turn the restore
// holds is the one its caller read when it worked out the targets (asRead,
// when the caller read one) and, read again now, still the one the turn
// found, and a *configChangedError, nothing restored, otherwise: the restore
// asks it once it has read the snapshot, before its first write.
func configStillAsRead(turn *config.FileLock, asRead []byte) error {
	if asRead != nil {
		if found, ok := turn.Found(); !ok || !bytes.Equal(found, asRead) {
			return &configChangedError{path: turn.Path(), err: &config.ChangedInTurnError{Path: turn.Path()}}
		}
	}
	switch err := turn.Check(); {
	case configMovedOn(err):
		return &configChangedError{path: turn.Path(), err: err}
	case err != nil:
		return fmt.Errorf("read %s before restoring anything: %w; nothing was restored", turn.Path(), err)
	}
	return nil
}

// configMovedOn reports whether err, a refusal of the restore's turn of the
// config file, says the config is no longer the one the turn read: another
// writer changed the file (config.ErrChangedInTurn), or its name now opens
// another file, a link repointed (config.ErrNameMoved). A restore takes the
// two alike, refusing before its first write with nothing restored, and at
// bridge.yaml's own write saying what it restored.
func configMovedOn(err error) bool {
	return errors.Is(err, config.ErrChangedInTurn) || errors.Is(err, config.ErrNameMoved)
}

// configChangedError is a restore's refusal, before its first write, of a
// config another writer changed since the restore's caller read it, or since
// the restore's turn did, or whose name a link repointed since opens another
// file: the targets may be the old config's. It names the config file and
// nothing it holds.
type configChangedError struct {
	path string
	err  error
}

func (e *configChangedError) Error() string {
	return fmt.Sprintf("%s is not the config this restore read when it worked out where each file goes: another writer "+
		"changed it since (a bridge command, an edit, or a bridge older than the config's lock), or it now opens another "+
		"file (a link at it repointed), so nothing was restored: run the restore again, to restore into what the config "+
		"names now", e.path)
}

// Unwrap is the turn's refusal, which config.ErrChangedInTurn matches.
func (e *configChangedError) Unwrap() error { return e.err }

// partialRestoreError is a restore's refusal at bridge.yaml's own write, of a
// config a writer that takes no turns (an edit, a bridge older than the
// config's lock) changed while the files before it were copied, or whose name
// a link repointed meanwhile opens another file: the restore leaves the
// config as it is, and says which files it had restored by then, which it had
// not, and that running the restore again finishes it, putting every file the
// snapshot holds back, bridge.yaml over that change.
type partialRestoreError struct {
	path                 string
	restored, unrestored []string
	err                  error
}

func (e *partialRestoreError) Error() string {
	done := "nothing"
	if len(e.restored) > 0 {
		done = strings.Join(e.restored, ", ")
	}
	return fmt.Sprintf("restore bridge.yaml: %s was changed by another writer while the restore ran (an edit, or a bridge "+
		"older than the config's lock), or now opens another file (a link at it repointed), and is left as it is; "+
		"restored before it: %s; not restored: %s: run the restore again to finish it, which restores every file the "+
		"snapshot holds, bridge.yaml over that change", e.path, done, strings.Join(e.unrestored, ", "))
}

// Unwrap is the turn's refusal, which config.ErrChangedInTurn matches.
func (e *partialRestoreError) Unwrap() error { return e.err }

// unrestoredFrom names the files of names, the snapshot's from bridge.yaml
// on, that the restore would write and has not: those the caller mapped to a
// target, the player's identity and reservation aside (written before the
// copies).
func unrestoredFrom(names []string, mapping map[string]string) []string {
	var out []string
	for _, name := range names {
		if name == PlayerUUIDFileName || name == engine.ReservationFileName || name == PlayerDSDFileName || mapping[name] == "" {
			continue
		}
		out = append(out, name)
	}
	return out
}

// playerFilesNeedABarrier is a restore's refusal, where no directory can be
// synced (atomicwrite.ErrNoDirectoryBarrier: Windows), of a snapshot holding
// the player's files: which of them it holds (the identity, player-uuid with
// its reservation when listed, and the DSD state), that nothing was restored,
// and the way through, removing them from a copy of the snapshot, which then
// restores the rest while this box keeps its own (backlog B745).
func playerFilesNeedABarrier(m Manifest, identity, dsd bool) error {
	var names []string
	if identity {
		names = append(names, PlayerUUIDFileName)
		if slices.Contains(m.Files, engine.ReservationFileName) {
			names = append(names, engine.ReservationFileName)
		}
	}
	if dsd {
		names = append(names, PlayerDSDFileName)
	}
	list := names[0]
	if n := len(names); n > 1 {
		list = strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return fmt.Errorf("restore: %w; the snapshot's %s cannot be restored here, each being written durably or not at all; "+
		"nothing was restored: remove %s from a copy of the snapshot to restore the rest, and this box keeps its own",
		atomicwrite.ErrNoDirectoryBarrier, list, list)
}

// restorePlayerDSD installs the snapshot's DSD state at target, in the data
// directory that holds it, durably and in place of the box's
// (dsdstate.WriteRestored), the restore's caller holding that directory's
// lock. A refusal says what the restore had written by then (restored), and
// how to restore the rest without the state. A failure once the state has
// landed (atomicwrite.ErrLanded: the writer renamed it into place, and the
// barrier after the rename failed) says the box's state is now the
// snapshot's, not known to survive a crash, and gives no advice to keep the
// box's state, which is gone (CodeRabbit on #1405: it said nothing was
// restored).
func restorePlayerDSD(target string, snapshot []byte, restored []string) error {
	err := fsutil.MkdirAll(filepath.Dir(target), 0o700)
	if err == nil {
		err = dsdstate.WriteRestored(target, snapshot)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, atomicwrite.ErrLanded) {
		done := "nothing else was restored"
		if len(restored) > 0 {
			done = "restored before it: " + strings.Join(restored, ", ") + ", and nothing after it"
		}
		return fmt.Errorf("restore %s: %w; this box's DSD state is now the snapshot's, and whether it survives a crash is uncertain; %s: run the restore again once the data directory can be synced", PlayerDSDFileName, err, done)
	}
	done := "nothing was restored"
	if len(restored) > 0 {
		done = "restored before it: " + strings.Join(restored, ", ")
	}
	return fmt.Errorf("restore %s: %w; %s: run the restore again, or remove %s from a copy of the snapshot to restore the rest and keep this box's DSD state", PlayerDSDFileName, err, done, PlayerDSDFileName)
}

// PruneResult reports what a Prune call did.
//
// `ReapOrphans`'s outcome is carried HERE rather than folded into Prune's
// error return, and that separation is the point. The orphan sweep can
// report a directory it could not classify — most importantly one whose
// `manifest.json` is unreadable rather than absent, which it deliberately
// refuses to delete — and that condition is (a) permanent for as long as
// the directory exists and (b) not a failure of the prune the caller
// actually asked for. Joined into the error return it made `bridge backup`
// exit 1 on EVERY run thereafter, and made `runBackupTicker` skip its
// "pruned N" line, even though the snapshot AND the keep-policy prune had
// both succeeded. Callers should surface ReapErr as a warning and keep
// going.
type PruneResult struct {
	// Deleted counts snapshot dirs removed by the keep-policy.
	Deleted int
	// Reaped counts manifest-less orphan dirs removed by the sweep.
	Reaped int
	// ReapErr is the orphan sweep's non-fatal outcome. Never nil-checked
	// as a prune failure — see the type docblock.
	ReapErr error
	// Skipped says the prune did not run this round, its orphan sweep
	// included, and SkippedFor why (backlog B653): another process's
	// verification or prune held the backups folder's lock (ErrBackupsBusy),
	// and the next round prunes; a check that did not end holds it still
	// (ErrCheckStillRunning), and the first round after it ends prunes; or no
	// lock was granted on it at all (ErrBackupsUnlocked), and no round prunes
	// until one is.
	Skipped    bool
	SkippedFor error
}

// Prune is PruneContext with a background context. Kept for the CLI and
// any caller with no scope to inherit.
func Prune(backupsRoot string, keep int) (PruneResult, error) {
	return PruneContext(context.Background(), backupsRoot, keep)
}

// PruneContext deletes the oldest snapshots in `backupsRoot`, keeping at
// most `keep` most recent. A `keep` of zero or below is treated as
// "retain everything"; the caller is responsible for clamping if
// they want a different floor.
//
// **`keep <= 0` disables the KEEP-POLICY, not the orphan sweep.** Callers
// must therefore invoke this unconditionally rather than guarding it with
// their own `keep > 0` check — an operator who has turned retention off
// still needs crash orphans reclaimed (they carry a near-full DB copy and
// nothing else in this package can ever remove them), and still needs the
// sweep's warnings surfaced.
//
// The context bounds the two genuinely unbounded loops: the per-directory
// manifest reads (`ListContext` exists precisely because a root with many
// snapshots — or one on a stalled network mount — takes arbitrarily long)
// and the delete loop. The serve-side ticker calls this from a ctx-bound
// goroutine that is joined at shutdown, so a prune stuck on a wedged mount
// would otherwise burn the whole shutdown grace.
//
// The returned error covers only the keep-policy prune (plus cancellation).
// Orphan-sweep problems ride on PruneResult.ReapErr — see PruneResult.
//
// **The keep-policy keeps what recovery needs** (backlog B653), reading each
// snapshot's database verdict alone (readVerdict): the `keep` newest stay as
// before, and beside them, beyond `keep` if they must, the newest snapshot
// whose database is VERIFIED; while none is, the newest snapshot written
// before verification (a legacy one, UNVERIFIED); the newest whose database
// is FAILED or INCOMPLETE, as evidence, one at most; and every snapshot a
// reader reads PENDING: one whose owner still owes it its verification
// (owner.go: its capture's, or a claim's, queued or under way, however old),
// or, with no owner lock to ask (a snapshot written before owners were
// kept), one younger than PendingBound. A PENDING whose owner is gone reads
// INCOMPLETE and is kept or pruned as one (backlog B653's second round), so a
// capture whose process died before its verification is pruned by the next
// round past `keep`. Every other snapshot is kept or pruned by `keep` as
// before, and none is removed whose owner holds it as it is removed
// (ownedNow).
//
// The whole prune, its orphan sweep included, runs holding the lock of the
// backups folder (LockFileName) where it resolves (resolveDir), so every
// path to one folder prunes under one lock, tried once: a round that finds
// it held (another process verifying or pruning), or where no lock is
// granted, removes nothing and says so (PruneResult.Skipped, SkippedFor).
//
// It holds the lock as every holder does (hold.go, backlog B653's fifth
// round): everything that can wait on a filesystem, the folder's resolution
// and the lock's open included, runs on a goroutine of its own, which its
// caller waits for until it answers, or, once ctx has ended or the prune's
// own bound (verifyDeadline and watchdogSlack) has passed, StopWriteBound
// more, as a verification's caller does; and under the lock, the marker's
// clearing and the prune run as one step, bounded verifyDeadline from the
// lock and StopWriteBound past the caller's stop, given up past it: the
// folder is marked until the step has ended, a verification, a claim or a
// prune behind it answering ErrCheckStillRunning, and the prune answers
// ErrPruneGivenUp, what it removed not known.
func PruneContext(ctx context.Context, backupsRoot string, keep int) (PruneResult, error) {
	return pruneContext(ctx, backupsRoot, keep, false)
}

// pruneContext is PruneContext, which with room set makes room for the
// snapshot about to be taken (pruneKeepPolicy).
func pruneContext(ctx context.Context, backupsRoot string, keep int, room bool) (PruneResult, error) {
	// An empty root is the sweep's refusal, as before, before anything
	// resolves it into the working directory.
	if strings.TrimSpace(backupsRoot) == "" {
		return reap(ctx, backupsRoot), nil
	}
	if err := ctx.Err(); err != nil {
		return PruneResult{}, err
	}
	// A folder a hold given up still holds is skipped at once, asking it
	// nothing (stuck.go).
	if check, held := stuckBy(backupsRoot); held {
		return PruneResult{Skipped: true, SkippedFor: stillRunning(check)}, nil
	}
	type answer struct {
		res PruneResult
		err error
	}
	done := make(chan answer, 1)
	h := newHold(ctx, "", backupsRoot)
	go func() {
		defer h.drop()
		defer h.release()
		res, err := pruneUnder(ctx, backupsRoot, keep, room, h)
		done <- answer{res, err}
	}()
	stop := ctx.Done()
	watchdog := time.NewTimer(verifyDeadline + watchdogSlack)
	defer watchdog.Stop()
	var expire <-chan time.Time
	for {
		select {
		case a := <-done:
			return a.res, a.err
		case <-stop:
			stop = nil
			if expire == nil {
				expire = time.After(StopWriteBound)
			}
		case <-watchdog.C:
			if expire == nil {
				expire = time.After(StopWriteBound)
			}
		case <-expire:
			h.abandon()
			why := ctx.Err()
			if why == nil {
				why = context.DeadlineExceeded
			}
			return PruneResult{}, fmt.Errorf("%w: it was left to end on its own, holding the snapshots' lock until it does (%w)", ErrPruneGivenUp, why)
		}
	}
}

// ErrPruneGivenUp is a prune's answer once it was given up (PruneContext):
// its removals, or a step before them, did not end within its bound, what it
// removed is not known, and it holds the backups folder until it ends
// (ErrCheckStillRunning, stuck.go).
var ErrPruneGivenUp = errors.New("the prune did not end within its bound and was given up, and holds the snapshots until it ends")

// pruneUnder is pruneContext's work, on a goroutine of its own, its hold h,
// which that goroutine lets go of once its caller has the answer.
func pruneUnder(ctx context.Context, backupsRoot string, keep int, room bool, h *hold) (PruneResult, error) {
	// A folder not made yet holds nothing to prune, and no lock to take.
	if _, err := lstat(backupsRoot); errors.Is(err, os.ErrNotExist) {
		return PruneResult{}, nil
	}
	root, err := resolveDir(backupsRoot)
	if err != nil {
		return PruneResult{}, fmt.Errorf("find the backups folder: %w", err)
	}
	key := ownerKey(root)
	unlock, err := lockBackupsWith(ctx, root, 0, folderToken(key))
	if errors.Is(err, ErrBackupsBusy) || errors.Is(err, ErrBackupsUnlocked) || errors.Is(err, ErrCheckStillRunning) {
		return PruneResult{Skipped: true, SkippedFor: err}, nil
	}
	if err != nil {
		return PruneResult{}, err
	}
	h.held(unlock, root, key, "")
	if h.gaveUp() {
		// Its caller gave it up while it took the lock: nothing runs.
		return PruneResult{}, fmt.Errorf("%w: its caller stopped waiting before it began", ErrPruneGivenUp)
	}
	type pruned struct {
		res PruneResult
		err error
	}
	p, ok := stepOf(h, h.lockedAt().Add(verifyDeadline), stepPruning, func(c, _ context.Context) pruned {
		clearStaleMarker(root)
		res, err := pruneHeld(c, root, keep, room)
		return pruned{res, err}
	}, nil)
	if !ok {
		why := ctx.Err()
		if why == nil {
			why = context.DeadlineExceeded
		}
		return PruneResult{}, fmt.Errorf("%w: %s did not end within its bound (%w)", ErrPruneGivenUp, stepPruning, why)
	}
	return p.res, p.err
}

// reap is the orphan sweep every prune runs first: crash-orphaned partial
// snapshots — dirs with no manifest.json that `List` (and therefore the
// keep-policy) can never see, so the keep-policy would leave them forever.
// Runs regardless of `keep` (an orphan is never a snapshot worth retaining).
// Best-effort: a reap error is REPORTED but never blocks the keep-policy
// prune. Prune is the natural wiring point — every snapshot path (ticker,
// admin, CLI) calls it right after a snapshot.
func reap(ctx context.Context, backupsRoot string) PruneResult {
	reaped, reapErr := reapOrphans(ctx, backupsRoot, orphanReapGrace)
	return PruneResult{Reaped: reaped, ReapErr: reapErr}
}

// onPrune, nil in production, runs as a prune begins, under the lock
// (SetOnPruneForTest).
var onPrune func()

// pruneHeld is pruneContext for a caller that holds the lock of the backups
// folder, given where it resolves: pruneContext's own, and a verification's
// Finish, which prunes under the hold its verdict was written in.
func pruneHeld(ctx context.Context, backupsRoot string, keep int, room bool) (PruneResult, error) {
	if onPrune != nil {
		onPrune()
	}
	res := reap(ctx, backupsRoot)
	if keep <= 0 {
		return res, nil
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	n, err := pruneKeepPolicy(ctx, backupsRoot, keep, room)
	res.Deleted = n
	return res, err
}

// pruneKeepPolicy deletes, by PruneContext's rule, the snapshots under
// backupsRoot that retention lets go, and answers how many it deleted. Its
// caller holds the backups folder's lock.
//
// With room set it makes room for the snapshot about to be taken
// (CaptureMakingRoom), by a keep one lower, never below one: the prune after
// that snapshot counts it as the newest and removes the oldest past keep, and
// this removes that same one now. Where a snapshot is dated now or later (the
// clock was set back) the new one would not be the newest, which one goes
// after it is not known, and keep stays.
func pruneKeepPolicy(ctx context.Context, backupsRoot string, keep int, room bool) (int, error) {
	manifests, err := ListContext(ctx, backupsRoot)
	if err != nil {
		return 0, err
	}
	if room && keep > 1 && len(manifests) > 0 && manifests[0].CreatedAt.Before(time.Now()) {
		keep--
	}
	if len(manifests) <= keep {
		return 0, nil
	}
	kept := keptByRecovery(manifests, keep)
	// `manifests` is newest-first; the trailing entries are the
	// oldest and the ones to delete. Use the on-disk DirName so the
	// dedup suffix from `uniqueDir` is preserved (rebuilding from
	// CreatedAt would miss "<stamp>-1" / "<stamp>-2" collisions).
	deleted := 0
	var errs []error
	for i, m := range manifests {
		if kept[i] {
			continue
		}
		// Between removals, not mid-removal: os.RemoveAll isn't
		// interruptible, and abandoning a half-removed snapshot dir would
		// manufacture exactly the manifest-less orphan the sweep above
		// exists to clean up.
		if err := ctx.Err(); err != nil {
			return deleted, errors.Join(errors.Join(errs...), err)
		}
		full := filepath.Join(backupsRoot, m.DirName)
		// A snapshot claimed for its check whose record holds no PENDING
		// (one read INCOMPLETE) is owed it all the same.
		if held, err := ownedNow(full); held {
			if err != nil {
				errs = append(errs, fmt.Errorf("ask whether %s is owed its check: %w", full, err))
			}
			continue
		}
		if err := os.RemoveAll(full); err != nil {
			// Best-effort: a single locked / permission-drifted snapshot
			// dir must not block reclaiming the older ones behind it, or
			// disk usage grows unbounded on a long-running bridge (a
			// fail-fast return left every snapshot past the first failure
			// un-pruned forever). Collect and keep going.
			errs = append(errs, fmt.Errorf("remove %s: %w", full, err))
			continue
		}
		_ = os.Remove(rootVetoPath(full))
		deleted++
	}
	return deleted, errors.Join(errs...)
}

// keptByRecovery is which of manifests (newest first, with the verdict a
// reader reads) the keep-policy keeps: the `keep` newest, and beside them
// the newest whose database is VERIFIED, or while none is the newest written
// before verification, the newest whose database is FAILED or INCOMPLETE,
// and every one a reader reads PENDING (readVerdict: its owner holds it, or
// it has no owner lock to ask and PendingBound has not passed).
func keptByRecovery(manifests []snapshotEntry, keep int) map[int]bool {
	kept := make(map[int]bool, len(manifests))
	for i := 0; i < keep && i < len(manifests); i++ {
		kept[i] = true
	}
	verified, legacy, evidence := -1, -1, -1
	for i, m := range manifests {
		switch m.Verdict.DatabaseState {
		case StateVerified:
			if verified < 0 {
				verified = i
			}
		case StateFailed, StateIncomplete:
			if evidence < 0 {
				evidence = i
			}
		}
		if m.Verdict.DatabaseState == StatePending || m.Verdict.FilesState == StatePending {
			kept[i] = true
		}
		if m.legacy() && legacy < 0 {
			legacy = i
		}
	}
	switch {
	case verified >= 0:
		kept[verified] = true
	case legacy >= 0:
		kept[legacy] = true
	}
	if evidence >= 0 {
		kept[evidence] = true
	}
	return kept
}

// ReapOrphans deletes snapshot subdirectories under backupsRoot that
// have no readable manifest.json AND whose directory mtime is older
// than `grace`. These are the residue of a snapshot whose writer died
// (SIGKILL / power-loss) between the DB copy and the manifest write:
// they carry a near-full bridge.db copy, `List` skips them (no
// manifest), and `Prune`'s keep-policy therefore can never reclaim
// them — so they accumulate unbounded across hard crashes. (The
// Snapshot deferred cleanup only covers graceful returns.)
//
// Returns the count reaped. Best-effort: a single un-removable dir
// doesn't block the others (errors are joined). A `grace` of zero or
// below reaps every manifest-less dir regardless of age (test
// affordance; production passes orphanReapGrace via Prune).
//
// A dir whose manifest is UNREADABLE (as opposed to absent) is REPORTED
// AND KEPT — permanently, with no "eventually reap it anyway" escape
// hatch. That is a deliberate choice, not an omission: an unreadable
// manifest is not evidence of a crash orphan (the AV-handle window above
// produces it on a perfectly good backup), the directory still holds a
// full bridge.db an operator can recover by hand, and a persistent EACCES
// would otherwise turn a healthy backup into a scheduled deletion. Since
// writeManifest is now atomic, a truncated manifest is no longer a state
// this package can produce; a persistent read error means something
// outside it needs the operator's attention, which is exactly what
// surfacing it through PruneResult.ReapErr does — where it is visible on
// every prune without failing the prune.
func ReapOrphans(backupsRoot string, grace time.Duration) (int, error) {
	return reapOrphans(context.Background(), backupsRoot, grace)
}

// reapOrphans is ReapOrphans bounded by ctx. Cancellation is checked
// BETWEEN directories — os.RemoveAll isn't interruptible, and stopping
// part-way through one would leave behind exactly the manifest-less
// residue this function exists to reclaim.
func reapOrphans(ctx context.Context, backupsRoot string, grace time.Duration) (int, error) {
	// Refuse an empty root. Not because os.ReadDir("") reads the working
	// directory, as the post-merge review of #531 said: it fails with ENOENT
	// on every platform (measured with go1.26.6 on macOS, Linux and Windows),
	// so an empty root would read as nothing there (readBackupsDir) and reap
	// nothing, silently. It is refused because an empty backupsRoot is a
	// misconfiguration the caller should hear about (PruneResult.ReapErr),
	// and because this check runs before anything can turn "" into the
	// working directory: filepath.Clean("") is ".", and filepath.Join("",
	// name) is relative to it, so a root resolved before the listing, or a
	// name joined onto an empty one, WOULD reap unrelated directories next to
	// wherever the bridge runs. TestReapOrphansRefusesAnEmptyRoot pins it.
	if strings.TrimSpace(backupsRoot) == "" {
		return 0, errors.New("backup: ReapOrphans requires a non-empty backups root")
	}
	entries, err := readBackupsDir(backupsRoot)
	if err != nil {
		return 0, err
	}
	now := time.Now()
	reaped := 0
	var errs []error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return reaped, errors.Join(errors.Join(errs...), err)
		}
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(backupsRoot, e.Name())
		// Reap only when the manifest is genuinely ABSENT — that is what
		// marks a snapshot whose writer died mid-run. Any OTHER read error
		// (EACCES, EIO, Windows ERROR_SHARING_VIOLATION while Defender or
		// the Search Indexer holds the file) means we simply couldn't tell,
		// and the pre-fix `err == nil` gate treated that as "crash orphan"
		// and os.RemoveAll'd a COMPLETE backup — silently, since Prune
		// discards the count and this package has no logger.
		//
		// That AV-holds-a-handle window is not hypothetical here; it is the
		// same one renameWithRetry exists for. RemoveAll would unlink the
		// manifest (AV handles usually carry FILE_SHARE_DELETE) then fail
		// the rmdir, leaving a dir that now genuinely has no manifest — so
		// the NEXT prune reaps it outright. A good backup died over two
		// cycles. Surface the error instead and keep the directory.
		if _, err := readManifest(filepath.Join(dir, ManifestFile)); !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				errs = append(errs, fmt.Errorf("read manifest %s: %w", dir, err))
			}
			continue
		}
		info, err := e.Info()
		if err != nil {
			// Vanished between ReadDir and Info (a concurrent prune / the
			// operator cleaning up) — nothing to reap.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Errorf("stat %s: %w", dir, err))
			continue
		}
		// Spare a dir younger than the grace — it may be an in-progress
		// snapshot that hasn't written its manifest yet. The dir mtime
		// bumps as Snapshot adds files and freezes at the crash instant.
		if grace > 0 && now.Sub(info.ModTime()) < grace {
			continue
		}
		// And one whose capture still holds it, however long it takes
		// (backlog B653's second round): its owner lock is taken right after
		// the directory is made, before anything is copied into it.
		if held, err := ownedNow(dir); held {
			if err != nil {
				errs = append(errs, fmt.Errorf("ask whether %s is a capture under way: %w", dir, err))
			}
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, fmt.Errorf("reap orphan %s: %w", dir, err))
			continue
		}
		_ = os.Remove(rootVetoPath(dir))
		reaped++
	}
	return reaped, errors.Join(errs...)
}

// snapshotEntry is List's return shape — Manifest plus the on-disk
// directory path so callers (admin UI, prune) can act on the entry
// without re-reading the directory list — and the verdict a reader reads in
// its record as it was listed (readVerdict: a snapshot with no record
// UNVERIFIED, a PENDING whose owner is gone, or with no owner lock past
// PendingBound, INCOMPLETE, a VERIFIED beside the bundle's veto INCOMPLETE),
// the one reading the pruner, the startup pass, the doctor and the console
// take (backlog B653), with what its owner lock said, asked of a record that
// holds a PENDING alone (probeOwner; OwnerNone otherwise).
type snapshotEntry struct {
	Manifest
	DirName string       `json:"dirName"`
	Verdict Verification `json:"-"`
	Owner   Ownership    `json:"-"`
}

// List returns the snapshots under `backupsRoot`, newest-first.
// Directories without a readable manifest are skipped (likely
// in-progress or corrupt — operator can clean them up by hand). A root
// not made yet lists nothing, and one that is not a folder fails the
// listing on every OS (readBackupsDir).
//
// Equivalent to ListContext with a background context. Kept for callers
// with no scope to inherit (the CLI) and for the ones where the listing
// is the whole point of the request.
func List(backupsRoot string) ([]snapshotEntry, error) {
	return ListContext(context.Background(), backupsRoot)
}

// readDir is os.ReadDir, the listing of the backups folder List and the
// orphan sweep take. A test lists through it as Windows lists a path that
// is not a folder (SetReadDirForTest).
var readDir = os.ReadDir

// lstat is os.Lstat, the prune's look at whether its backups folder is
// there, and a test's stand-in for a metadata path that does not answer
// (SetMetadataForTest).
var lstat = os.Lstat

// errNotADirectory is what a listing of the backups folder answers when
// something that is not a folder stands where it goes. It is never
// syscall.ENOTDIR: on Windows that is Errno(ERROR_PATH_NOT_FOUND), which
// matches os.ErrNotExist, so a caller asking whether the folder is there
// would read the answer as no.
var errNotADirectory = errors.New("not a directory")

// readBackupsDir is the listing of the backups folder List and the orphan
// sweep take: nothing, and no error, while nothing is there (no snapshot
// has been taken yet), and an error while something that is not a folder
// is. os.ReadDir answers a file with ENOTDIR on every OS, and on Windows
// ENOTDIR is ERROR_PATH_NOT_FOUND, which matches os.ErrNotExist, so a file
// where the folder goes listed as no backups on Windows alone (B604's
// fourth round: the console answered 200 there and 500 elsewhere). A
// listing that reports nothing there or not a directory asks Lstat, whose
// not-exist alone is nothing there. Anything else there, a link to nothing
// included, through which a snapshot cannot make the folder either, fails
// the listing with errNotADirectory, naming the folder, on every OS; a
// folder there was made since the listing, which found none.
func readBackupsDir(backupsRoot string) ([]os.DirEntry, error) {
	entries, err := readDir(backupsRoot)
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return entries, err
	}
	info, err := os.Lstat(backupsRoot)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case info.IsDir():
		return nil, nil
	}
	return nil, &os.PathError{Op: "open", Path: backupsRoot, Err: errNotADirectory}
}

// ListContext is List, bounded by ctx.
//
// The cancellation point is per-directory, which is where the cost is:
// each entry means an open + read + JSON parse of its manifest, so a root
// holding many snapshots — or one on a stalled network mount — can take
// arbitrarily long. Callers on a request path (the 10s-polled jobs
// endpoint) need to be able to stop.
func ListContext(ctx context.Context, backupsRoot string) ([]snapshotEntry, error) {
	entries, err := readBackupsDir(backupsRoot)
	if err != nil {
		return nil, err
	}
	out := make([]snapshotEntry, 0, len(entries))
	now := time.Now()
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(backupsRoot, e.Name())
		m, err := readManifest(filepath.Join(dir, ManifestFile))
		if err != nil {
			continue
		}
		own := OwnerNone
		if m.hasPending() {
			own = probeOwner(dir)
		}
		out = append(out, snapshotEntry{Manifest: m, DirName: e.Name(), Verdict: readVerdict(m, now, vetoedAt(dir), own, e.Name()), Owner: own})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

// --- Internal helpers ---
//
// vacuumInto, the manifest database's copy, is in vacuum.go.

// readSnapshotFile reads the snapshot's file at srcPath whole, as copyFile
// reads a source: a named pipe refused at once, a Windows sharing violation
// waited out.
func readSnapshotFile(srcPath string) ([]byte, error) {
	var data []byte
	err := atomicwrite.ReadWithRetryCtx(context.Background(), func() error {
		var err error
		data, err = fsutil.ReadAsFile(srcPath)
		return err
	})
	return data, err
}

// readFileFirst is a restore's readSnapshotFile of the snapshot's file name
// before its first write, on readFirst's worker, refusing on any failure
// (the file's absence too, which errors.Is still reads).
func readFileFirst(ctx context.Context, snap, name string) ([]byte, error) {
	return readFirst(ctx, snap, "read", name, func(func(string)) ([]byte, error) {
		data, err := readSnapshotFile(filepath.Join(snap, name))
		if err != nil {
			err = fmt.Errorf("restore %s: %w; nothing was restored", name, err)
		}
		return data, err
	}, nil)
}

// copyFile is an atomic byte-for-byte copy: write to `<dir>/.tmp-*`
// then rename onto `dstPath`. The intermediate file is mode `mode`
// so a power-loss after rename leaves the right perms.
func copyFile(srcPath, dstPath string, mode os.FileMode) error {
	return copyFileCtx(context.Background(), srcPath, dstPath, mode)
}

// copyFileCtx lets a snapshot cancel a sharing-violation backoff. Only the
// source open is retried; the copy and its commit still happen exactly once.
// OpenAsFile refuses a named pipe without waiting for a writer.
func copyFileCtx(ctx context.Context, srcPath, dstPath string, mode os.FileMode) error {
	_, _, err := copyFileHashed(ctx, srcPath, dstPath, mode)
	return err
}

// copyFileHashed is copyFileCtx answering the size and SHA-256 of the bytes
// it wrote, the snapshot's baseline of the copy (backlog B653).
func copyFileHashed(ctx context.Context, srcPath, dstPath string, mode os.FileMode) (int64, string, error) {
	var in *os.File
	err := atomicwrite.ReadWithRetryCtx(ctx, func() error {
		var err error
		in, _, err = fsutil.OpenAsFile(srcPath)
		return err
	})
	if err != nil {
		return 0, "", err
	}
	defer in.Close()
	return writeSnapshotFile("copy", dstPath, in, mode)
}

// baselineOf is the baseline of the file at path, read once from its start,
// stopping when ctx ends: a snapshot's database copy, which SQLite wrote.
func baselineOf(ctx context.Context, path, name string) (Baseline, error) {
	f, err := os.Open(path)
	if err != nil {
		return Baseline{}, err
	}
	defer f.Close()
	size, sum, err := hashPaced(&pacer{ctx: ctx}, f)
	if err != nil {
		return Baseline{}, err
	}
	return Baseline{Name: name, Size: size, SHA256: sum}, nil
}

// writeFrom is copyFile's commit: one temp file, one KeepOwner, then
// rename onto dstPath. It streams r, so Restore's database copy never
// holds the file in memory. Restore hands it the signed-out account
// through bytes.NewReader, so that account is a single write.
func writeFrom(dstPath string, r io.Reader, mode os.FileMode) error {
	_, _, err := writeFromHashed(dstPath, r, mode)
	return err
}

// writeFromHashed is writeFrom answering the size and SHA-256 (hex) of the
// bytes it wrote, hashed as they stream into the temp file.
func writeFromHashed(dstPath string, r io.Reader, mode os.FileMode) (int64, string, error) {
	return writeFromHashedWithHook(dstPath, r, mode, nil)
}

// writeFromHashedWithHook exposes the staged pathname immediately before chmod.
func writeFromHashedWithHook(dstPath string, r io.Reader, mode os.FileMode, beforeMode func(string)) (int64, string, error) {
	return stageHashed(filepath.Dir(dstPath), dstPath, dstPath, r, mode, beforeMode, nil)
}

// stageHashed is writeFromHashedWithHook staging r in dir, given ref's owner,
// its name handed created (where set) as soon as it is made, and renamed over
// commit unless that is "", a restore's stage (backlog B927).
func stageHashed(dir, ref, commit string, r io.Reader, mode os.FileMode, beforeMode, created func(string)) (int64, string, error) {
	tmp, err := os.CreateTemp(dir, ".bridge-bak-*")
	if err != nil {
		return 0, "", err
	}
	tmpName := tmp.Name()
	if created != nil {
		created(tmpName)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	// Panic-safety FD close (LIFO order — runs before Remove). See
	// internal/auth/auth.go for the rationale.
	defer func() { _ = tmp.Close() }()
	// The owner of what this replaces (a restore's live file), or of the
	// directory (a snapshot's copy): the service must read both.
	if err := fsutil.KeepOwner(tmp, ref); err != nil {
		return 0, "", err
	}

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if beforeMode != nil {
		beforeMode(tmpName)
	}
	if err := tmp.Chmod(mode); err != nil {
		return 0, "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return 0, "", err
	}
	if err := tmp.Close(); err != nil {
		return 0, "", err
	}
	if commit != "" {
		if err := atomicwrite.RenameWithRetry(tmpName, commit); err != nil {
			return 0, "", err
		}
	}
	committed = true
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// stageCopy is a restore's stage of the snapshot's file at srcPath (backlog
// B927), renamed over dstPath at the file's turn: made in dstPath's directory
// or, while that is not there, in its nearest ancestor that is (the same
// filesystem), whose owner it takes, and read through an unpaced pacer
// (dbFile): a stop ends it between two chunks, and one before it makes none.
// check judges the copy by its size and SHA-256; one it refuses is removed.
func stageCopy(ctx context.Context, srcPath, dstPath, step string, mode os.FileMode, created func(string), check func(n int64, sum string) error) (tmp string, err error) {
	defer func() {
		if err != nil {
			tmp, err = "", fmt.Errorf("restore %s: %w; nothing was restored", filepath.Base(srcPath), err)
		}
	}()
	var in *os.File
	if err = atomicwrite.ReadWithRetryCtx(ctx, func() (err error) {
		in, _, err = fsutil.OpenAsFile(srcPath)
		return err
	}); err != nil {
		return "", err
	}
	readStep(step, "opened")
	defer in.Close()
	dir, ref := filepath.Dir(dstPath), dstPath
	for _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) && filepath.Dir(dir) != dir; _, err = os.Stat(dir) {
		dir, ref = filepath.Dir(dir), dir
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	n, sum, err := stageHashed(dir, ref, "", &dbFile{f: in, p: &pacer{ctx: ctx}}, mode,
		func(string) { readStep(step, "staged") }, func(name string) { tmp = name; created(name); readStep(step, "made") })
	if err == nil {
		if err = check(n, sum); err != nil {
			_ = os.Remove(tmp)
		}
	}
	return tmp, err
}

// copyFault is why a restore refuses its staged copy of the snapshot's file
// name, n bytes whose SHA-256 is sum: for the database, no bytes, or another
// size or SHA-256 than the baseline its manifest records, where it records one.
func (m Manifest) copyFault(name string, n int64, sum string) error {
	b, recorded := m.baseline(name)
	switch {
	case name != ManifestDBFileName:
	case n == 0:
		return errors.New("the snapshot's database holds no bytes")
	case recorded && n != b.Size:
		return fmt.Errorf("the snapshot's database holds %d bytes, not the %d its manifest records", n, b.Size)
	case recorded && sum != b.SHA256:
		return errors.New("the snapshot's database is not the one its manifest records: its SHA-256 differs")
	}
	return nil
}

// signedOutAdminAuth reads a snapshot's console account and returns it
// with its sessions signed out (adminauth.SignedOutFile). Restore calls it
// before its loop, so an account that does not parse fails the restore
// before any file is written. read is false when the snapshot lists the
// file but does not hold it; the loop skips such a file the same way.
func signedOutAdminAuth(srcPath string) (out []byte, read bool, err error) {
	raw, err := os.ReadFile(srcPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("restore %s: %w", AdminAuthFileName, err)
	}
	out, _, err = adminauth.SignedOutFile(raw, time.Now())
	if err != nil {
		return nil, false, fmt.Errorf("restore %s: %w", AdminAuthFileName, err)
	}
	return out, true, nil
}

// snapshotPlayerUUID reads a snapshot's copy of the player's UUID by the
// rule the player reads its own with (config.ReadPlayerUUIDFile). Restore
// calls it before its loop, so a copy that does not hold one UUID fails the
// restore before any file is written: neither the box's identity nor any
// other file is replaced, and no identity is made from it. read is false
// when the snapshot lists the file but does not hold it, which the loop
// skips the same way; removing the copy is how an operator restores the
// rest of such a snapshot and leaves the box's identity as it is.
func snapshotPlayerUUID(srcPath string) (id string, read bool, err error) {
	id, err = config.ReadPlayerUUIDFile(srcPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", false, nil
	case errors.Is(err, config.ErrNotOnePlayerUUID):
		return "", false, fmt.Errorf("restore %s: %w, so the player cannot have the identity it had; nothing was restored: "+
			"remove it from the snapshot to restore the rest and leave this box's player identity as it is", PlayerUUIDFileName, err)
	case err != nil:
		return "", false, fmt.Errorf("restore %s: %w; nothing was restored", PlayerUUIDFileName, err)
	}
	return id, true, nil
}

// writeManifest commits the snapshot metadata ATOMICALLY — temp file in
// the same directory, then rename — rather than truncating the
// destination in place.
//
// This is load-bearing, not hygiene. `manifest.json` is the file that
// distinguishes a complete snapshot from a crash orphan, and it is written
// LAST, after a possibly-multi-GB DB copy. A hard crash (SIGKILL,
// power-loss) partway through a plain `os.WriteFile` leaves a TRUNCATED
// file: `readManifest` then returns a decode error, which is neither
// "present" nor `os.ErrNotExist`, so `List` skips the dir, `Prune`'s
// keep-policy can never select it, and `ReapOrphans` deliberately refuses
// to delete it (a read error is not evidence of a crash orphan — see its
// docblock). Nothing in this package could ever remove that directory, and
// every subsequent `Prune` returned its error forever, which the CLI
// reports as a failed `bridge backup` (exit 1) on every run thereafter.
//
// With the rename, a crash leaves either NO manifest (a genuine orphan,
// reaped after the grace) or a complete one. There is no truncated state
// to produce.
//
// Mirrors copyFile's shape in this package (CreateTemp → write → Chmod →
// Sync → close → atomicwrite.RenameWithRetry, which absorbs the Windows
// AV-scan-on-close rename window). The distinct temp prefix makes a stray
// temp identifiable as manifest-side rather than file-copy-side.
func writeManifest(path string, m Manifest) error {
	return writeManifestWithHook(path, m, nil)
}

// writeManifestWithHook exposes the staged pathname immediately before chmod.
func writeManifestWithHook(path string, m Manifest, beforeMode func(string)) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".bridge-bak-manifest-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpName)
		}
	}()
	// Panic-safety FD close (LIFO order — runs before Remove). See
	// internal/auth/auth.go for the rationale.
	defer func() { _ = tmp.Close() }()
	if err := fsutil.KeepOwner(tmp, path); err != nil {
		return err
	}

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if beforeMode != nil {
		beforeMode(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := atomicwrite.RenameWithRetry(tmpName, path); err != nil {
		return err
	}
	committed = true
	return nil
}

func readManifest(path string) (Manifest, error) {
	var m Manifest
	data, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("decode %s: %w", path, err)
	}
	return m, nil
}

// createUniqueSnapshotDir is the atomic alternative to a stat-then-
// mkdir uniqueness check. Two snapshots that hit the same second
// (rare but possible from a tight test loop) would otherwise race
// the existence check; this loop relies on `os.Mkdir` returning
// `os.ErrExist` on collision (kernel-atomic) and tries successive
// "-1", "-2" suffixes until one succeeds.
func createUniqueSnapshotDir(backupsRoot string, t time.Time) (string, error) {
	base := filepath.Join(backupsRoot, t.UTC().Format(timestampLayout))
	// Test candidates lazily — the base path succeeds >99% of the time,
	// so building all 100 fallback strings up front is wasted work.
	for i := 0; i < 100; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", base, i)
		}
		if err := fsutil.Mkdir(candidate, 0o700); err == nil {
			return candidate, nil
		} else if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("backup: 100 snapshot dirs already exist for %s", base)
}

// EnsureBackupsDir is a small convenience that creates the backups
// root with the right permissions if it doesn't yet exist. Useful
// for the periodic ticker on a fresh `bridge init`.
func EnsureBackupsDir(dataDir string) error {
	return fsutil.MkdirAll(filepath.Join(dataDir, BackupsDirName), 0o700)
}

// SensitivityNotice is the warning Snapshot writes to the operator
// — exposed as a constant so the CLI, the admin UI, and the docs
// all show the same wording.
const SensitivityNotice = "WARNING: backups contain the TLS private key and token hashes. Treat as secret-grade material — store with the same care as the live bridge state."

// LooksLikeSnapshotDir returns true when `path` contains a readable,
// well-formed `manifest.json` (any positive schema version). Used by
// the Restore CLI's pre-flight validation to surface a clear "this
// isn't a snapshot directory" error before loading config — the
// schema-version compatibility check happens later in Restore so
// that a future-version snapshot produces a precise mismatch error
// rather than a generic "not recognized" rejection.
func LooksLikeSnapshotDir(path string) bool {
	m, err := readManifest(filepath.Join(path, ManifestFile))
	if err != nil {
		return false
	}
	return m.SchemaVersion > 0
}

// trimTrailingSlash makes "<path>/" and "<path>" equivalent for the
// CLI restore arg. Cosmetic — the underlying ReadFile / ReadDir
// calls accept either, but accepting both keeps shell-completion
// idiosyncrasies from confusing operators.
func trimTrailingSlash(p string) string {
	return strings.TrimRight(p, string(os.PathSeparator))
}

// CleanSnapshotPath normalizes the operator-supplied snapshot path
// before use. Exported for the CLI; tests use it too so the canonical
// shape is one definition.
func CleanSnapshotPath(p string) string {
	return trimTrailingSlash(filepath.Clean(p))
}
