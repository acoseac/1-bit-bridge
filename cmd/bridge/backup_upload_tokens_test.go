package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// restorableUploadInstall is an install that bridge backup and bridge restore
// run on, with one paired device and no upload token.
func restorableUploadInstall(t *testing.T) uploadInstall {
	t.Helper()
	cfg, data, _ := seedRestorableInstall(t, closedAdminAddr(t))
	return uploadInstallAt(t, cfg, data)
}

// requirePhone fails the test unless the install's file of devices takes the
// raw token of the device with id.
func (in uploadInstall) requirePhone(t *testing.T, raw, id string) {
	t.Helper()
	store, err := auth.OpenStore(in.tokens)
	if err != nil {
		t.Fatal(err)
	}
	if tok, ok := store.Validate(raw); !ok || tok.ID != id {
		t.Errorf("the device's token answers (%q, %v), want %q", tok.ID, ok, id)
	}
}

// requireNoUploadTokensIn fails the test unless the snapshot in dir holds the
// devices' tokens and neither the file of the upload tokens nor, in a file of
// any other name, one of marks: a token's id, its raw form or its hash.
func requireNoUploadTokensIn(t *testing.T, dir string, marks ...string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, tokensFileName)); err != nil {
		t.Errorf("the snapshot holds no devices' tokens: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, uploadTokensFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the snapshot holds %s (%v)", uploadTokensFileName, err)
	}
	requireNoRawTokenIn(t, dir, marks)
}

// TestARestoreBringsBackNoRevokedUploadToken: bridge backup leaves the upload
// tokens out of its snapshot, and bridge restore leaves the file that stands as
// it is to the byte. The token that was there when the snapshot was taken and
// was revoked since stays refused, the one made since goes on working, and the
// device revoked since is back, as a restore of the devices' file means it to
// be. Both commands run as an operator runs them, so the files are the ones
// buildBackupSources and buildRestoreTargets name.
func TestARestoreBringsBackNoRevokedUploadToken(t *testing.T) {
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error { return nil }))
	persistentMedium(t)
	in := restorableUploadInstall(t)
	idA, rawA := in.pairUpload(t, "library-a", "Attic server")
	in.requireUpload(t, rawA, idA)
	a, err := in.uploadStore().Get(idA)
	if err != nil {
		t.Fatal(err)
	}
	snap := runBackup(t, in.cfg)
	requireNoUploadTokensIn(t, snap, rawA, idA, a.Hash)

	for _, id := range []string{idA, in.device.ID} {
		if stdout, stderr, code := in.bridge(t, "token revoke", id); code != 0 {
			t.Fatalf("token revoke %s exited %d, stdout %q, stderr %q", id, code, stdout, stderr)
		}
	}
	idB, rawB := in.pairUpload(t, "library-b", "Cellar server")
	since := readFileT(t, in.uploads)

	if code, stdout, stderr := runRestoreYes(t, in.cfg, snap); code != 0 {
		t.Fatalf("restore exited %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	in.requirePhone(t, in.phone, in.device.ID)
	if got := readFileT(t, in.uploads); !bytes.Equal(got, since) {
		t.Errorf("the restore changed the upload tokens:\n%s\nwant\n%s", got, since)
	}
	in.requireUpload(t, rawB, idB)
	in.requireUpload(t, rawA, "")
}

// TestASnapshotOfAnotherMachineBringsNoUploadToken: restored onto a machine that
// has no upload token, a snapshot makes none and no file for them; restored
// onto one that has its own, it leaves them as they are. The devices of the
// machine it was taken on come along both times.
func TestASnapshotOfAnotherMachineBringsNoUploadToken(t *testing.T) {
	t.Cleanup(atomicwrite.SetSyncDirForTest(func(string) error { return nil }))
	persistentMedium(t)
	for _, tc := range []struct {
		name string
		own  bool
	}{{"onto a machine with none", false}, {"onto a machine with its own", true}} {
		t.Run(tc.name, func(t *testing.T) {
			in := restorableUploadInstall(t)
			_, theirs := in.pairUpload(t, "library-a", "Attic server")
			taken := runBackup(t, in.cfg)
			snap := filepath.Join(t.TempDir(), filepath.Base(taken))
			copyTree(t, taken, snap)

			// The other machine is set up at the same paths, for a restore takes
			// no snapshot whose config names another data directory. So this
			// one's files go, but not its backups folder, whose lock the check
			// of the snapshot can hold a moment longer than the command runs.
			entries, err := os.ReadDir(in.data)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if !e.Type().IsRegular() {
					continue
				}
				if err := os.Remove(filepath.Join(in.data, e.Name())); err != nil {
					t.Fatal(err)
				}
			}
			var id, raw string
			var before []byte
			if tc.own {
				id, raw = in.pairUpload(t, "library-b", "Cellar server")
				before = readFileT(t, in.uploads)
			}

			if code, stdout, stderr := runRestoreYes(t, in.cfg, snap); code != 0 {
				t.Fatalf("restore exited %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			in.requirePhone(t, in.phone, in.device.ID)
			in.requireUpload(t, theirs, "")
			if !tc.own {
				if _, err := os.Lstat(in.uploads); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the restore left %s there (%v)", uploadTokensFileName, err)
				}
				return
			}
			if got := readFileT(t, in.uploads); !bytes.Equal(got, before) {
				t.Errorf("the restore changed the upload tokens:\n%s\nwant\n%s", got, before)
			}
			in.requireUpload(t, raw, id)
		})
	}
}
