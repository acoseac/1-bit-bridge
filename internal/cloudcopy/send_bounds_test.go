package cloudcopy_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
)

// TestTheEngineLogsNothing: what goes wrong is the caller's to tell. The
// library's line of every request is in the log, of a session in which no file
// came through, and there is none of this package's, nor one that names the
// token, the folder at home or what the library gave as its reason.
func TestTheEngineLogsNothing(t *testing.T) {
	a, l, h := pair(t)
	h.write("a.flac", "a")
	h.write("b.exe", "b")
	h.write("c.flac", "c")
	a.put("c.flac", "another program's")
	l.on("commit", altered(func(in map[string]any) {
		files(in)[0]["state"], files(in)[0]["reason"] = "received", "a reason of its own"
	}))
	results := h.becomes("received refused other", h.batch("a.flac", "b.exe", "c.flac"))
	if results[0].Reason != "a reason of its own" {
		t.Errorf("the reason is %q", results[0].Reason)
	}
	if asked := strings.Fields(l.requests()); len(a.log.Lines("http")) != len(asked) {
		t.Errorf("the library's lines of %q are not in the log: %q", asked, a.log.All())
	}
	if said := a.log.Carrying(a.token, h.dir, "a reason of its own", "cloudcopy", ".exe"); len(said) > 0 {
		t.Errorf("the log has %q", said)
	}
}

// TestTheTokenIsNowhereButInItsHeader has runs end in every way there is. The
// token is in no log line (newAttic), in no error, record or outcome
// (home.holds), and in no other place of a request than its header (line).
func TestTheTokenIsNowhereButInItsHeader(t *testing.T) {
	for name, plan := range map[string]func(*line, *home){
		"no answer":    func(l *line, _ *home) { l.on("create", swallowed); l.on("list", swallowed) },
		"a refusal":    func(l *line, _ *home) { l.on("create", said(507, `{"error":"insufficient_storage"}`)) },
		"a long word":  func(l *line, h *home) { l.on("chunk", said(400, `{"error":"`+h.line.attic.token+`"}`)) },
		"no sense":     func(l *line, h *home) { l.on("commit", said(200, h.line.attic.token)) },
		"another kind": func(l *line, h *home) { l.on("commit", said(200, `{"files":[{"path":{"`+h.line.attic.token+`":1}}]}`)) },
		"another server": func(_ *line, h *home) {
			h.trust = &tls.Config{ServerName: "elsewhere.invalid", RootCAs: h.trust.RootCAs}
		},
		"nobody there": func(_ *line, h *home) { h.library.URL = cloudcopy.Named("https://127.0.0.1:1") },
		"no address":   func(_ *line, h *home) { h.library.URL = "http://" + strings.TrimPrefix(h.library.URL, "https://") },
	} {
		t.Run(name, func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", "a")
			plan(l, h)
			if results, err := h.send(t.Context(), h.batch("a.flac")); err == nil {
				t.Errorf("the run ended well: %+v", results)
			}
		})
	}
	_, l, h := pair(t)
	h.write("a.flac", "a")
	l.on("chunk", said(503, `{"error":"`+l.attic.token+`"}`))
	h.becomes("copied", h.batch("a.flac")) // after a wait, whose reason the caller hears
}

// TestARunLeavesNothingRunning ends runs in every way, again and again. Each
// closes its connections, whatever still lay on them, and no goroutine of any
// of them is left.
func TestARunLeavesNothingRunning(t *testing.T) {
	_, l, h := pair(t)
	good := h.trust
	n := 0
	batch := func() []cloudcopy.BatchFile {
		n++
		name := fmt.Sprintf("%03d.flac", n)
		h.write(name, music(name, aChunk+1))
		h.record, h.trust, h.at = nil, good, func(string) {}
		return h.batch(name)
	}
	quiet := func() int {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			l.mu.Lock()
			open := l.open
			l.mu.Unlock()
			if open == 0 {
				return runtime.NumGoroutine()
			}
			if time.Now().After(end) {
				t.Fatalf("%d connections of ended runs are still open", open)
			}
		}
	}
	h.becomes("copied", batch())
	before := quiet()
	kind := func(err error) cloudcopy.Kind {
		var why *cloudcopy.SessionError
		errors.As(err, &why)
		if why == nil {
			return ""
		}
		return why.Kind
	}
	for range 3 {
		h.becomes("copied", batch())

		ctx, stop := context.WithCancel(t.Context())
		l.on("chunk", func(l *leg) { l.whole(); stop(); <-l.r.Context().Done(); broken() })
		if _, err := h.send(ctx, batch()); err != context.Canceled {
			t.Errorf("a stopped run ended with %v", err)
		}
		l.on("create", unanswered)
		l.on("list", stalled)
		if _, err := h.send(t.Context(), batch()); kind(err) != cloudcopy.KindNotReached {
			t.Errorf("a run without an answer ended with %v", err)
		}
		l.on("chunk", endless(`{"id":"`, "a"))
		if _, err := h.send(t.Context(), batch()); kind(err) != cloudcopy.KindNotUnderstood {
			t.Errorf("a run with an endless answer ended with %v", err)
		}
		files := batch()
		h.at = nth("pause", 3, func() { panic(died{}) })
		if _, err := h.send(t.Context(), files); err != errDied {
			t.Errorf("a run that was to die ended with %v", err)
		}
		files = batch()
		h.trust = &tls.Config{RootCAs: x509.NewCertPool()}
		if _, err := h.send(t.Context(), files); kind(err) != cloudcopy.KindNotReached {
			t.Errorf("a run without a certificate to trust ended with %v", err)
		}
	}
	for end := time.Now().Add(20 * time.Second); quiet() > before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			var all strings.Builder
			_ = pprof.Lookup("goroutine").WriteTo(&all, 1)
			t.Fatalf("%d goroutines, and %d before these runs:\n%s", quiet(), before, all.String())
		}
	}
}

// TestTheChunkIsTheLibrarysWithinBounds: the library says how much it takes at a
// time, and this bridge sends that, but never less than 64 KiB, which would take
// for ever, nor more than 4 MiB, which it would have to hold.
func TestTheChunkIsTheLibrarysWithinBounds(t *testing.T) {
	const kib = 1 << 10
	for says, want := range map[int64]int64{0: 64 * kib, -1: 64 * kib, 1: 64 * kib, 100_000: 100_000, 4096 * kib: 4096 * kib, 1 << 50: 4096 * kib} {
		t.Run(fmt.Sprint(says), func(t *testing.T) {
			_, l, h := pair(t)
			h.write("a.flac", music("a", int(want)+1))
			l.on("create", altered(func(in map[string]any) { in["chunkBytes"] = says }))
			h.becomes("copied", h.batch("a.flac"))
			var got []int64
			for _, r := range l.asked {
				if r.what == "chunk" {
					got = append(got, r.size)
				}
			}
			if len(got) != 2 || got[0] != want || got[1] != 1 {
				t.Errorf("the chunks had %d bytes, want %d and 1", got, want)
			}
		})
	}
}

// madeUp is a file of zeros on the disk, for its Stat alone, and something else
// for everybody who reads it.
type madeUp struct {
	*os.File
	size int64
	of   []byte
}

func (m madeUp) ReadAt(p []byte, at int64) (n int, err error) {
	for n < len(p) && at < m.size {
		one := copy(p[n:min(len(p), n+int(min(m.size-at, 1<<30)))], m.of[at%int64(len(m.of)):])
		n, at = n+one, at+int64(one)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// counting is a library that keeps nothing but the digest of what arrives.
type counting struct {
	mu            sync.Mutex
	size, at, one int64 // the file's, how much of it is there, and the largest chunk
	of            hash.Hash
}

func (c *counting) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	file := map[string]any{"id": "f", "path": "big.wav", "size": c.size}
	status, answer := http.StatusOK, map[string]any{"id": "s", "chunkBytes": int64(1) << 40, "files": []any{file}}
	switch {
	case r.Method == http.MethodPut:
		n, _ := io.Copy(c.of, r.Body)
		c.at, c.one = c.at+n, max(c.one, n)
		file["offset"] = c.at
		answer = file
	case strings.HasSuffix(r.URL.Path, "/commit"):
		file["state"], file["sha256"] = "stored", hex.EncodeToString(c.of.Sum(nil))
	default:
		_, _ = io.Copy(io.Discard, r.Body)
		status = http.StatusCreated
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(versionHeader, "1")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

// TestMemoryDoesNotGrowWithAFile sends a file of 1 GiB, which nobody has on a
// disk, and looks now and then at what is live on the heap. Garbage does not count:
// there is the more of it the more is live, and the connections that the tests before
// this one have closed stay live for half a minute and more. As these go, the growth
// is counted from the least there was.
func TestMemoryDoesNotGrowWithAFile(t *testing.T) {
	size := int64(1 << 30)
	if testing.Short() {
		size = 256 << 20
	}
	at := t.TempDir() + "/big.wav"
	f, err := os.Create(at)
	must(t, err)
	must(t, firstOf(f.Truncate(size), f.Close()))
	pattern := []byte(music("a made-up file", 1<<20+7))
	open := func() (cloudcopy.Handle, error) {
		f, err := os.Open(at)
		return madeUp{f, size, pattern}, err
	}
	h, err := open()
	must(t, err)
	seen, err := h.Stat()
	must(t, firstOf(err, h.Close()))

	library := &counting{size: size, of: sha256.New()}
	srv := httptest.NewUnstartedServer(library)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	heap := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	live := func() uint64 { runtime.GC(); metrics.Read(heap); return heap[0].Value.Uint64() }
	least, grown, looks := live(), uint64(0), 0
	results, err := cloudcopy.Send(t.Context(), cloudcopy.Batch{
		Files: []cloudcopy.BatchFile{{Name: "big.wav", Seen: seen, Open: open}},
		Library: func() (cloudcopy.Library, string, bool) {
			return cloudcopy.Library{URL: cloudcopy.Named(srv.URL), Token: cloudcopy.NewSecret("token")}, "sign-in", true
		},
		SaveRecord: func(cloudcopy.SessionRecord) error { return nil },
		Next:       func(context.Context) error { return nil },
		Pause: func(context.Context) {
			if looks++; looks%32 == 0 {
				is := live()
				least = min(least, is)
				grown = max(grown, is-least)
			}
		},
		Sleep: func(context.Context, time.Duration, cloudcopy.SessionError) {
			t.Error("there was something to wait for")
		},
		Moved: func() {},
		Now:   time.Now,
	}.Tested(srv.Client().Transport.(*http.Transport).TLSClientConfig, nil))
	if err != nil || outcomes(results) != "copied" {
		t.Fatalf("the run ended with %v and %+v", err, results)
	}
	if want := int(size>>20+1) + int(size>>22); looks != want || library.one != 4<<20 {
		t.Errorf("there were %d pauses, want %d, and the largest chunk had %d bytes", looks, want, library.one)
	}
	t.Logf("the heap grew by %d KiB over a file of %d MiB", grown>>10, size>>20)
	if grown > 64<<20 {
		t.Errorf("the heap grew by %d MiB over a file of %d MiB", grown>>20, size>>20)
	}
}
