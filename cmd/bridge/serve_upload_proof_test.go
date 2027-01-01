package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// upload.receiverProofFile in a running bridge (backlog B2023): serve's own pass reads
// the document, and only where the bridge takes music from another one.

// proofSettings are the settings of a receiver that waits for proof, its staging folder
// and the document beside in's settings file, and the document's path.
func (in receivingInstall) proofSettings() (settings, proof string) {
	dir := filepath.Dir(in.cfg)
	proof = filepath.Join(dir, "proof.json")
	return "upload:\n  receiver: true\n  minFreeBytes: 1\n  stagingDir: '" + filepath.Join(dir, "staging") +
		"'\n  receiverProofFile: '" + proof + "'\n", proof
}

// TestServeCallsAReceivedFileStoredOnTheProofsWordAlone: with upload.receiverProofFile
// set, a song from another bridge is `received` once it is in the library. Serve counts
// it and writes down that it waits, and says `stored` only once the document names it,
// which the pass at the next start reads.
func TestServeCallsAReceivedFileStoredOnTheProofsWordAlone(t *testing.T) {
	const song, body = "Band/Album/01 Song.flac", "not really a song"
	files := fmt.Sprintf(`{"files":[{"path":%q,"size":%d}]}`, song, len(body))
	in := newReceivingInstall(t)
	settings, proof := in.proofSettings()
	backlog := func(s receivingServe, want int64) {
		t.Helper()
		var got struct{ BacklogBytes *int64 }
		if status := s.ask(t, http.MethodGet, s.base+"/v1/uploads/capacity", in.sender, "", &got); status != http.StatusOK || got.BacklogBytes == nil {
			t.Errorf("the capacity = %d and no count of what waits", status)
		} else if *got.BacklogBytes != want {
			t.Errorf("%d bytes wait, want %d", *got.BacklogBytes, want)
		}
	}
	checked := func(s receivingServe, want string) {
		t.Helper()
		var got uploadAnswer
		if status := s.ask(t, http.MethodPost, s.base+"/v1/uploads/check", in.sender, files, &got); status != http.StatusOK || len(got.Files) != 1 || got.Files[0].State != want {
			t.Errorf("the check = %d %+v, want the song %s", status, got, want)
		}
	}

	s := in.serve(t, settings)
	backlog(s, 0)
	var session, committed uploadAnswer
	if status := s.ask(t, http.MethodPost, s.base+"/v1/uploads/sessions", in.sender, files, &session); status != http.StatusCreated {
		t.Fatalf("the session = %d %+v", status, session)
	}
	at := s.base + "/v1/uploads/sessions/" + session.ID
	if status := s.ask(t, http.MethodPut, at+"/files/"+session.Files[0].ID+"?offset=0", in.sender, body, &struct{}{}); status != http.StatusOK {
		t.Fatalf("the song's bytes = %d", status)
	}
	if status := s.ask(t, http.MethodPost, at+"/commit", in.sender, "", &committed); status != http.StatusOK || len(committed.Files) != 1 || committed.Files[0].State != "received" {
		t.Fatalf("the commit = %d %+v, want the song received", status, committed)
	}
	checked(s, "received")
	backlog(s, int64(len(body)))
	var waiting struct {
		Files []struct {
			Path string
			Size int64
		}
	}
	if err := json.Unmarshal(readFileBytes(t, filepath.Join(in.data, "unproven.json")), &waiting); err != nil {
		t.Fatal(err)
	}
	if len(waiting.Files) != 1 || waiting.Files[0].Path != song || waiting.Files[0].Size != int64(len(body)) {
		t.Errorf("unproven.json names %+v, want the song", waiting.Files)
	}
	stopServed(t, s.servedBridge)

	// A document counts that was listed more than two minutes after the start, and a clock
	// may be two minutes ahead of this one. So one that is comes again and again, for the
	// pass at the next start to find one of a moment after it.
	stored := time.Now()
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			listed := time.Now().Add(2*time.Minute - time.Millisecond)
			doc := fmt.Sprintf(`{"schemaVersion":1,"listedAt":%q,"files":[{"path":%q,"size":%d,"storedAt":%q}]}`,
				listed.Format(time.RFC3339Nano), song, len(body), stored.Format(time.RFC3339Nano))
			err := os.WriteFile(proof+".new", []byte(doc), 0o644)
			if err == nil {
				// Windows replaces no file that the bridge has open: the next turn does it.
				if err = os.Rename(proof+".new", proof); runtime.GOOS == "windows" {
					err = nil
				}
			}
			if err != nil {
				stopped <- err
				return
			}
			select {
			case <-stop:
				stopped <- nil
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		if err := <-stopped; err != nil {
			t.Errorf("the document could not be written: %v", err)
		}
	})
	rec := loggingtest.Record(t)
	s = in.serve(t, settings)
	untilServed(t, func() bool { return len(rec.Lines("the storage has confirmed received files")) > 0 }, "the pass that reads the document")
	checked(s, "stored")
	backlog(s, 0)
}

// TestAProofFileWithoutTheReceiverChangesNothing: on a bridge that takes no music from
// other bridges, by its switch or as a demo, upload.receiverProofFile has no effect,
// which serve says once, and the console's own uploads are as they were.
func TestAProofFileWithoutTheReceiverChangesNothing(t *testing.T) {
	const line = "upload.receiverProofFile has no effect: this bridge takes no music from other bridges"
	on := func(in receivingInstall) string { settings, _ := in.proofSettings(); return settings }
	for _, tc := range []struct {
		name     string
		settings func(receivingInstall) string
		console  int
	}{
		{"the switch is off", func(receivingInstall) string {
			return "upload:\n  enabled: true\n  minFreeBytes: 1\n  receiverProofFile: proof.json\n"
		}, http.StatusCreated},
		{"a demo", func(in receivingInstall) string { return on(in) + "demo:\n  enabled: true\n" }, http.StatusForbidden},
		{"a demo whose file could not be used", func(receivingInstall) string {
			return "upload:\n  receiver: true\n  minFreeBytes: 1\n  receiverProofFile: proof.json\ndemo:\n  enabled: true\n"
		}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.Record(t)
			in := newReceivingInstall(t)
			s := in.serve(t, tc.settings(in))
			if got := len(rec.Lines(line)); got != 1 {
				t.Errorf("serve says %d times that the setting has no effect, want once", got)
			}
			var got uploadAnswer
			if status := s.ask(t, http.MethodPost, s.console+"/api/upload/sessions", "", `{"files":[{"path":"Album/01.flac","size":4}]}`, &got); status != tc.console {
				t.Errorf("the console answers an upload of its own %d %q, want %d", status, got.Error, tc.console)
			}
			if _, err := os.Lstat(filepath.Join(in.data, "unproven.json")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a list of what waits is there: %v", err)
			}
		})
	}
}
