package api

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// junctionOrFail makes a directory junction at link that leads to target.
func junctionOrFail(t *testing.T, target, link string) {
	t.Helper()
	cmd, err := exec.LookPath("cmd")
	if err != nil {
		t.Fatalf("cmd: %v", err)
	}
	if out, err := exec.Command(cmd, "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func TestTheRoutesServeNothingThroughAJunctionIntoTheDataDirectory(t *testing.T) {
	tmp := t.TempDir()
	music := filepath.Join(tmp, "Music")
	state := filepath.Join(tmp, "state")
	writeFenceFile(t, filepath.Join(music, "a.flac"), trackBytes)
	writeFenceFile(t, filepath.Join(state, "library.bin"), stateBytes)
	writeFenceFile(t, filepath.Join(state, "sub", "c.bin"), stateBytes)
	junctionOrFail(t, state, filepath.Join(music, "to-state"))
	junctionOrFail(t, filepath.Join(state, "sub"), filepath.Join(music, "to-sub"))

	// A listing goes by the name alone, and nothing it names there is served.
	lib := newFenceLibrary(t, []string{music}, state, nil)
	requireNames(t, "the root", lib.listNames(t, ""), "a.flac", "to-state", "to-sub")
	lib.requireAnsweredAsMissing(t, "nothing.bin", "to-state", "to-state/library.bin", "to-sub", "to-sub/c.bin")
	lib.requireServed(t, "a.flac", trackBytes)
}

func TestTheRoutesServeNothingOfADataDirectoryConfiguredThroughAJunction(t *testing.T) {
	tmp := t.TempDir()
	music := filepath.Join(tmp, "Music")
	state := filepath.Join(music, "state")
	writeFenceFile(t, filepath.Join(music, "a.flac"), trackBytes)
	writeFenceFile(t, filepath.Join(state, "library.bin"), stateBytes)
	configured := filepath.Join(tmp, "configured")
	junctionOrFail(t, state, configured)

	lib := newFenceLibrary(t, []string{music}, configured, nil)
	requireNames(t, "the root", lib.listNames(t, ""), "a.flac", "state")
	lib.requireAnsweredAsMissing(t, "nothing.bin", "state", "state/library.bin", "STATE/library.bin")
	lib.requireServed(t, "a.flac", trackBytes)
}
