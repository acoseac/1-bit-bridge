package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/testverdict"
)

// The operands that make a run of this test binary the process of
// TestNothingIsAskedOfOneBitCloudBeforeAPress, and of TestServeEndsAPhonesSignInWithItsPairing.
const (
	beforeAPressRole = "cloud-copy-before-a-press"
	phonesSignInRole = "cloud-copy-of-a-phone"
)

// inACloudProcess runs the test helper of this binary in a process of its own, with role as its
// one operand, and fails the test unless it passes there. Go reads once in a process where its
// proxy is, so whoever counts the requests to 1-bit Cloud (countCloudRequests) needs one.
func inACloudProcess(t *testing.T, helper, role string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, exe, "-test.run=^"+helper+"$", "-test.v", "-test.count=1", "-test.timeout=2m",
		"--", role).CombinedOutput()
	testverdict.RequireNamed(t, string(out), err, helper, "PASS")
}

// onlyAs skips the helper that calls it in every process but the one started with role, and fails
// it where that one was given anything beside it.
func onlyAs(t *testing.T, role string) {
	t.Helper()
	if flag.Arg(0) != role {
		t.Skipf("only the process that inACloudProcess starts as %s runs this", role)
	}
	if flag.NArg() != 1 {
		t.Fatalf("it takes nothing beside its role: %q", flag.Args())
	}
}

// TestNothingIsAskedOfOneBitCloudBeforeAPress: the promise of a feature that is on by default
// (backlog B2059). A bridge with nothing written of it, and no file of it, offers it and does
// nothing else: until somebody signs it in, it asks 1-bit Cloud nothing and makes no file, whatever
// page is opened, and the press is its one request. Neither its start nor the press saves the
// settings, and both work where they cannot be saved.
//
// The account service's address is a constant of internal/cloudcopy, so every request goes to a
// proxy that counts, and that lets none of them out.
func TestNothingIsAskedOfOneBitCloudBeforeAPress(t *testing.T) {
	inACloudProcess(t, "TestBeforeAPressHelperProcess", beforeAPressRole)
}

// TestBeforeAPressHelperProcess is that process.
func TestBeforeAPressHelperProcess(t *testing.T) {
	onlyAs(t, beforeAPressRole)
	asked := countCloudRequests(t)

	var presses int64
	for _, locked := range []bool{false, true} {
		b := newCloudBridge(t, "", "")
		var settings []byte
		b.serve(t, func(*serveOpts) {
			settings = readFileT(t, b.cfg)
			if locked {
				readOnly(t, b.cfg, 0o400)
				readOnly(t, filepath.Dir(b.cfg), 0o500)
			}
		})
		b.signIn(t, cloudcopy.StateSignedOut)
		for path, has := range map[string]string{
			"/": `href="/cloud"`, "/cloud": `id="cloud"`, "/api/cloud-copy/plan": `"state":"none"`, "/api/cloud-copy/copy": `"state":"none"`,
		} {
			if code, body := b.get(t, path); code != http.StatusOK || !strings.Contains(body, has) {
				t.Errorf("settings that cannot be saved %t: %s answers %d, and has %s: %t", locked, path, code, has, strings.Contains(body, has))
			}
		}
		// The page asks this of a bridge that is signed in, as somebody opens it: whether the
		// permission still stands. Without a sign-in there is none to ask about.
		code, body, err := postAdminJSON(t.Context(), "http://"+b.console+"/api/cloud-copy/stands", "{}")
		if err != nil || code != http.StatusOK || !strings.Contains(body, `"state":"signed-out"`) {
			t.Errorf("settings that cannot be saved %t: whether the permission stands is %d %s (%v)", locked, code, body, err)
		}
		if n := asked.Load() - presses; n != 0 {
			t.Errorf("settings that cannot be saved %t: before a press the bridge has asked 1-bit Cloud %d times", locked, n)
		}
		if files := cloudFilesIn(t, b.cfg); files != nil {
			t.Errorf("settings that cannot be saved %t: before a press the bridge has made %q", locked, files)
		}

		code, body, err = postAdminJSON(t.Context(), "http://"+b.console+"/api/cloud-copy/sign-in", "{}")
		if err != nil || code != http.StatusAccepted || !strings.Contains(body, `"state":"asking"`) {
			t.Fatalf("settings that cannot be saved %t: the press is %d %s (%v)", locked, code, body, err)
		}
		presses++
		untilAsked(t, asked, presses)
		stopServed(t, b.servedBridge)
		if n := asked.Load(); n != presses {
			t.Errorf("settings that cannot be saved %t: 1-bit Cloud was asked %d times, want %d, once for each press", locked, n, presses)
		}
		if got := readFileT(t, b.cfg); !bytes.Equal(got, settings) {
			t.Errorf("the settings were saved:\n%s\nwant them as they were:\n%s", got, settings)
		}
	}

	// A start that has something to ask does ask here, and its file is found: the sign-out that
	// this bridge's last run did not finish.
	other := newCloudBridge(t, "", signInEnding)
	other.serve(t)
	untilAsked(t, asked, presses+1)
	if files := cloudFilesIn(t, other.cfg); !slices.Equal(files, []string{cloudcopy.FileName}) {
		t.Errorf("the files of an unfinished sign-out are %q, want %s", files, cloudcopy.FileName)
	}
	stopServed(t, other.servedBridge)
}

// TestServeEndsAPhonesSignInWithItsPairing: serve hands the sign-in the store of paired phones that
// its console and its API go by. The console names the phone that began the sign-in, and "Revoke" on
// the Devices page ends it: 1-bit Cloud is told. Before that it was asked one thing, whether the
// permission still stands, and only once the page said that somebody had opened it.
func TestServeEndsAPhonesSignInWithItsPairing(t *testing.T) {
	inACloudProcess(t, "TestAPhonesSignInHelperProcess", phonesSignInRole)
}

// TestAPhonesSignInHelperProcess is that process.
func TestAPhonesSignInHelperProcess(t *testing.T) {
	onlyAs(t, phonesSignInRole)
	persistentMedium(t)
	asked := countCloudRequests(t)
	b := newCloudBridge(t, "", "")
	phones, err := auth.OpenStore(filepath.Join(b.data, tokensFileName))
	if err != nil {
		t.Fatal(err)
	}
	const name = "a phone of the serve tests"
	_, phone, err := phones.Mint(name)
	if err != nil {
		t.Fatal(err)
	}
	writeTokenFile(t, b.file, signInHead+`"byToken":"`+phone.ID+`","step":"active",`+signInLibrary+`,"issue":1}`)
	b.serve(t)
	if st := b.signIn(t, cloudcopy.StateSignedIn); st.Phone != name {
		t.Errorf("the console says %+v, want the phone's name", st)
	}
	for _, path := range append([]string{"/cloud"}, cloudReads...) {
		if path != "/cloud" {
			path = "/api/cloud-copy/" + path
		}
		b.get(t, path)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("a start and the page's reads have asked 1-bit Cloud %d times", n)
	}

	opened := make(chan string, 1)
	go func() {
		code, body, err := postAdminJSON(t.Context(), "http://"+b.console+"/api/cloud-copy/stands", "{}")
		opened <- fmt.Sprintf("%d %s %v", code, body, err)
	}()
	untilAsked(t, asked, 1)
	revoke, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, "http://"+b.console+"/api/tokens/"+phone.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(revoke)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("the console's Revoke is %d, want 204", resp.StatusCode)
	}
	untilAsked(t, asked, 2)
	// The end answers whoever waits for the question, which it has called off.
	if said := <-opened; !strings.HasPrefix(said, "200 ") || !strings.Contains(said, `"state":"ending"`) {
		t.Errorf("the page's question is answered %s, want the end", said)
	}
	if st := b.signIn(t, cloudcopy.StateEnding); st.Reason != "unpaired" {
		t.Errorf("the console says %+v, want that the phone is no longer paired", st)
	}
	stopServed(t, b.servedBridge)
	if n := asked.Load(); n != 2 {
		t.Errorf("1-bit Cloud was asked %d times, want 2: whether the permission stands, and its end", n)
	}
}

// untilAsked waits until 1-bit Cloud has been asked n times.
func untilAsked(t *testing.T, asked *atomic.Int64, n int64) {
	t.Helper()
	for giveUp := serveGiveUpTime(t); asked.Load() < n; time.Sleep(5 * time.Millisecond) {
		if !giveUp.IsZero() && time.Now().After(giveUp) {
			t.Fatalf("1-bit Cloud was asked %d times, want %d", asked.Load(), n)
		}
	}
}

// countCloudRequests puts a proxy before every request that this process makes beyond its own
// host, and answers the number of those for 1-bit Cloud. None of these has an answer before the
// test ends, so that no bridge asks a second time because the first failed. Any other is refused.
func countCloudRequests(t *testing.T) *atomic.Int64 {
	t.Helper()
	asked, over := &atomic.Int64{}, make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "cloud.1-bit.app:443" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		asked.Add(1)
		<-over
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(func() {
		close(over)
		proxy.Close()
	})
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	for _, name := range []string{"NO_PROXY", "no_proxy", "REQUEST_METHOD"} {
		t.Setenv(name, "")
	}
	// This is the look that counts for the process. Had anything asked before, the requests below
	// would go to the real service.
	by, err := http.ProxyFromEnvironment(httptest.NewRequest(http.MethodPost, "https://cloud.1-bit.app/", nil))
	if err != nil || by == nil || by.String() != proxy.URL {
		t.Fatalf("a request to 1-bit Cloud would go by %v (%v), want %s", by, err, proxy.URL)
	}
	return asked
}

// cloudFilesIn names the files of the feature in the install whose settings file is cfg, a write
// that was cut off among them. It opens none: serve may run there, whose own files come and go.
func cloudFilesIn(t *testing.T, cfg string) (names []string) {
	t.Helper()
	err := filepath.WalkDir(filepath.Dir(cfg), func(_ string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && strings.Contains(e.Name(), "cloud-copy") {
			names = append(names, e.Name())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// readOnly takes from this user the right to write path until the test ends. It keeps neither
// root nor, for a folder, Windows from writing.
func readOnly(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	})
}
