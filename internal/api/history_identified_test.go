package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/api/statewire"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/dsn"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	_ "modernc.org/sqlite"
)

func identifiedTestHandler(s *Server, store identifiedHistoryStore) http.Handler {
	return withCtxTimeout(10*time.Second, s.authed(s.rateLimitWrite(func(w http.ResponseWriter, r *http.Request) {
		rep := s.handleIdentifiedHistoryBatch(r.Context(), store, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rep.status)
		if rep.body != nil {
			_ = json.NewEncoder(w).Encode(rep.body)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"error": rep.errCode, "message": rep.errMsg})
	})))
}

func doIdentifiedReq(t *testing.T, h http.Handler, ctx context.Context, token, dt string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/history/identified-batch", body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if dt != "" {
		req.Header.Set("X-Device-Token", dt)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

type fakeIdentifiedStore struct {
	err   error
	calls int
	seen  map[string]manifest.IdentifiedHistoryRow
}

func (f *fakeIdentifiedStore) InsertIdentifiedHistoryBatch(ctx context.Context, events []manifest.IdentifiedHistoryRow) ([]manifest.IdentifiedHistoryResult, error) {
	f.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.seen == nil {
		f.seen = map[string]manifest.IdentifiedHistoryRow{}
	}
	out := make([]manifest.IdentifiedHistoryResult, len(events))
	for i, e := range events {
		k := e.SourceIncarnation + "|" + e.HistoryEventID
		if prev, ok := f.seen[k]; ok {
			if reflect.DeepEqual(prev, e) {
				out[i] = manifest.IdentifiedHistoryResult{Outcome: manifest.IdentifiedOutcomeOrdinaryOnly, Reason: manifest.IdentifiedReasonNotShared}
			} else {
				out[i] = manifest.IdentifiedHistoryResult{Outcome: manifest.IdentifiedOutcomeIDConflict}
			}
			continue
		}
		f.seen[k] = e
		out[i] = manifest.IdentifiedHistoryResult{Outcome: manifest.IdentifiedOutcomeOrdinaryOnly, Reason: manifest.IdentifiedReasonNotShared}
	}
	return out, nil
}

type errAfterReader struct {
	prefix []byte
	pos    int
	err    error
}

func (e *errAfterReader) Read(p []byte) (int, error) {
	if e.pos < len(e.prefix) {
		n := copy(p, e.prefix[e.pos:])
		e.pos += n
		return n, nil
	}
	return 0, e.err
}

func requireErr(t *testing.T, label string, rr *httptest.ResponseRecorder, wantStatus int, wantCode, wantMsg string) {
	t.Helper()
	var env struct{ Error, Message string }
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s: bad error body %q: %v", label, rr.Body.String(), err)
	}
	if rr.Code != wantStatus || env.Error != wantCode || (wantMsg != "" && env.Message != wantMsg) {
		t.Errorf("%s: got %d %q %q, want %d %q %q", label, rr.Code, env.Error, env.Message, wantStatus, wantCode, wantMsg)
	}
}

func TestIdentifiedPOST(t *testing.T) {
	token, dt, srv, _ := newHistoryTestServer(t)
	ctx := context.Background()
	validEv := `{"events":[{"historyEventId":"4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":1765800000000000001,"durationUsed":12.5}]}`

	// Live mux stays unregistered: full valid fixture on a known DB path gets
	// plain 404, matches no registered route, and writes zero ordinary rows,
	// zero identified evidence rows, and zero history_sync_state counter bump
	// (verified after closing the Store so no extra descriptor touches a live DB).
	liveDir := t.TempDir()
	liveDB := filepath.Join(liveDir, "bridge.db")
	liveCfg := &config.Config{LibraryRoots: []string{t.TempDir()}, ListenAddress: ":7788", LibraryName: "T"}
	liveAuth, err := auth.OpenStore(filepath.Join(liveDir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	liveTok, _, err := liveAuth.Mint("test")
	if err != nil {
		t.Fatal(err)
	}
	seedStore, err := manifest.OpenStore(liveDB)
	if err != nil {
		t.Fatal(err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatal(err)
	}
	ordBefore, evBefore, cntBefore := readClosedHistoryStateCounts(t, liveDB)
	if ordBefore != 0 || evBefore != 0 || cntBefore != 0 {
		t.Fatalf("live mux initial closed-db state = (%d,%d,%d), want (0,0,0)", ordBefore, evBefore, cntBefore)
	}
	liveStore, err := manifest.OpenStore(liveDB)
	if err != nil {
		t.Fatal(err)
	}
	liveClosed := false
	t.Cleanup(func() {
		if !liveClosed {
			_ = liveStore.Close()
		}
	})
	liveSrv := New(liveCfg, liveAuth, nil, "fp").WithDeviceRegistrar(liveStore).WithHistoryStore(liveStore)
	for _, rt := range liveSrv.routeRegistry() {
		path := rt.pattern
		if _, p, ok := strings.Cut(rt.pattern, " "); ok {
			path = p
		}
		if path == "/v1/history/identified-batch" {
			t.Errorf("live mux unexpectedly registered %q", rt.pattern)
		}
	}
	resp := doReq(t, liveSrv, http.MethodPost, "/v1/history/identified-batch", liveTok, dt, validEv)
	if body := readBodyString(t, resp); resp.StatusCode != http.StatusNotFound || body != muxNotFoundBody {
		t.Errorf("live mux = %d %q, want 404 %q", resp.StatusCode, body, muxNotFoundBody)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Errorf("live mux Content-Type = %q, want text/plain; charset=utf-8", ct)
	}
	if n, err := liveStore.HistoryEventCount(ctx); err != nil || n != 0 {
		t.Errorf("live mux wrote %d ordinary rows (%v)", n, err)
	}
	if err := liveStore.Close(); err != nil {
		t.Fatal(err)
	}
	liveClosed = true
	ordAfter, evAfter, cntAfter := readClosedHistoryStateCounts(t, liveDB)
	if ordAfter != ordBefore || evAfter != evBefore || cntAfter != cntBefore {
		t.Errorf("live mux closed-db state changed: before=(%d,%d,%d) after=(%d,%d,%d)",
			ordBefore, evBefore, cntBefore, ordAfter, evAfter, cntAfter)
	}

	fs := &fakeIdentifiedStore{}
	h := identifiedTestHandler(srv, fs)
	for _, tok := range []string{"", "wrong-token"} {
		requireErr(t, "auth "+tok, doIdentifiedReq(t, h, ctx, tok, dt, strings.NewReader(validEv)), 401, "unauthorized", "")
	}
	for _, badDT := range []string{"", "NOT-HEX!"} {
		requireErr(t, "dt "+badDT, doIdentifiedReq(t, h, ctx, token, badDT, strings.NewReader(validEv)), 400, "device_token_required", "")
	}
	requireErr(t, "nil store", doIdentifiedReq(t, identifiedTestHandler(srv, nil), ctx, token, dt, strings.NewReader(validEv)), 404, "playback_history_not_supported", "")
	for _, stErr := range []error{errors.New("disk full"), manifest.ErrDurableHistoryUnsupported, manifest.ErrDurableHistoryNoLocks} {
		es := &fakeIdentifiedStore{err: stErr}
		requireErr(t, stErr.Error(), doIdentifiedReq(t, identifiedTestHandler(srv, es), ctx, token, dt, strings.NewReader(validEv)), 500, "internal", "")
		if len(es.seen) != 0 {
			t.Errorf("store err %v wrote %d rows", stErr, len(es.seen))
		}
	}

	// Empty events array [].
	rr := doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(`{"events":[]}`))
	var ans statewire.BatchAnswer
	if rr.Code != 202 || json.Unmarshal(rr.Body.Bytes(), &ans) != nil || ans.Accepted != 0 || ans.Dropped != 0 || ans.Results == nil || len(ans.Results) != 0 {
		t.Fatalf("empty batch = %d %s", rr.Code, rr.Body.String())
	}

	// Cancellation & late parse failure write nothing.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	cs := &fakeIdentifiedStore{}
	requireErr(t, "cancel", doIdentifiedReq(t, identifiedTestHandler(srv, cs), cctx, token, dt, strings.NewReader(validEv)), 500, "internal", "")
	if len(cs.seen) != 0 {
		t.Fatalf("cancel wrote %d rows", len(cs.seen))
	}
	ls := &fakeIdentifiedStore{}
	late := &errAfterReader{prefix: []byte(`{"events":[` + validEv[11:len(validEv)-2] + `,{"path":`), err: io.ErrUnexpectedEOF}
	requireErr(t, "late parse", doIdentifiedReq(t, identifiedTestHandler(srv, ls), ctx, token, dt, late), 400, "bad_request", "")
	if ls.calls != 0 {
		t.Fatalf("late parse called store %d times", ls.calls)
	}

	// Real write limiter in middleware chain returns 429 rate_limited when exhausted.
	srv.writeRateLimiter = newTokenRateLimiter(1, 1)
	if r1 := doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(`{"events":[]}`)); r1.Code != 202 {
		t.Fatalf("rate first = %d", r1.Code)
	}
	requireErr(t, "rate second", doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(`{"events":[]}`)), 429, "rate_limited", "")
}

func TestIdentifiedBounds(t *testing.T) {
	token, dt, srv, _ := newHistoryTestServer(t)
	ctx := context.Background()
	fs := &fakeIdentifiedStore{}
	h := identifiedTestHandler(srv, fs)

	var golden struct {
		Cases []struct {
			Status int             `json:"status"`
			JSON   json.RawMessage `json:"json"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(readStatewireGolden(t, "history-identified.json"), &golden); err != nil {
		t.Fatal(err)
	}
	wantEnv := map[int]struct{ code, msg string }{}
	for _, c := range golden.Cases {
		if c.Status == 413 || c.Status == 400 {
			var e struct{ Error, Message string }
			_ = json.Unmarshal(c.JSON, &e)
			wantEnv[c.Status] = struct{ code, msg string }{e.Error, e.Message}
		}
	}

	makeBatch := func(n int, tmpl string) string {
		var sb strings.Builder
		sb.WriteString(`{"events":[`)
		for i := range n {
			if i > 0 {
				sb.WriteByte(',')
			}
			fmt.Fprintf(&sb, tmpl, i+1)
		}
		sb.WriteString(`]}`)
		return sb.String()
	}
	goodTmpl := `{"historyEventId":"4bf2a3b4-c5d6-4e7f-a608-%012d","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":1765800000000000001,"durationUsed":5}`
	badUUIDTmpl := `{"historyEventId":"4bf2a3b4-c5d6-4e7f-a608-%012d","sourceIncarnation":"BAD","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":1,"durationUsed":5}`

	// Exact 4 MiB (with whitespace) and exact 200 items accepted.
	pad4M := `{"events":[]}` + strings.Repeat(" ", statewire.IdentifiedBatchMaxBytes-len(`{"events":[]}`))
	if rr := doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(pad4M)); rr.Code != 202 {
		t.Fatalf("exact 4 MiB = %d %s", rr.Code, rr.Body.String())
	}
	exact200 := makeBatch(statewire.IdentifiedBatchMaxEvents, goodTmpl)
	if rr := doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(exact200)); rr.Code != 202 {
		t.Fatalf("exact 200 = %d %s", rr.Code, rr.Body.String())
	}

	// Precedence: 4 MiB byte cap > 201 items on syntactically valid array > shape; zero writes.
	for name, body := range map[string]string{
		"4MiB+1_trailing":       pad4M + " ",
		"4MiB+1_invalid_json":   "{bad" + strings.Repeat(" ", statewire.IdentifiedBatchMaxBytes),
		"201_valid":             makeBatch(statewire.IdentifiedBatchMaxEvents+1, goodTmpl),
		"201_bad_uuid_priority": makeBatch(statewire.IdentifiedBatchMaxEvents+1, badUUIDTmpl),
		"201_overflow_num_tail": exact200[:len(exact200)-2] + `,{"durationUsed":1e400}]}`,
	} {
		before := fs.calls
		requireErr(t, "413 "+name, doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(body)), 413, wantEnv[413].code, wantEnv[413].msg)
		if fs.calls != before {
			t.Errorf("413 %s called store", name)
		}
	}

	// Overflow past 200 must not allocate structs per overflow item.
	many := `{"events":[` + strings.Repeat("{},", 3000) + `{}]}`
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)
	rr := doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(many))
	runtime.ReadMemStats(&mAfter)
	if rr.Code != 413 || mAfter.TotalAlloc-mBefore.TotalAlloc > 2<<20 {
		t.Fatalf("3001 overflow: code=%d alloc=%d", rr.Code, mAfter.TotalAlloc-mBefore.TotalAlloc)
	}

	// 400 bad_request cases (zero writes).
	for name, body := range map[string]string{
		"malformed":       `{"events":[`,
		"array_root":      `[]`,
		"extra_key":       `{"events":[],"extra":1}`,
		"missing_events":  `{}`,
		"null_events":     `{"events":null}`,
		"object_events":   `{"events":{}}`,
		"repeated_events": `{"events":[],"events":[]}`,
		"trailing_value":  `{"events":[]} {}`,
		"null_item":       `{"events":[null]}`,
		"num_item":        `{"events":[1]}`,
		"bad_dur_type":    `{"events":[{"historyEventId":"4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":1,"durationUsed":"x"}]}`,
		"bad_source_uuid": `{"events":[{"historyEventId":"4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7","sourceIncarnation":"90E7F809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":1,"durationUsed":1}]}`,
		"bad_prod_uuid":   `{"events":[{"historyEventId":"4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"nope","path":"A/1.flac","startedAt":1,"durationUsed":1}]}`,
		"syntax_past_200": exact200[:len(exact200)-2] + `,{bad}]}`,
	} {
		before := fs.calls
		requireErr(t, "400 "+name, doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(body)), 400, wantEnv[400].code, wantEnv[400].msg)
		if fs.calls != before {
			t.Errorf("400 %s called store", name)
		}
	}
}

func TestIdentifiedMixed(t *testing.T) {
	run := func(t *testing.T, useReal bool) {
		token, dt, srv, mstore := newHistoryTestServer(t)
		ctx := context.Background()
		var store identifiedHistoryStore = &fakeIdentifiedStore{}
		if useReal {
			store = mstore
		}
		h := identifiedTestHandler(srv, store)

		var golden struct {
			Cases []struct {
				JSON json.RawMessage `json:"json"`
			} `json:"cases"`
		}
		if err := json.Unmarshal(readStatewireGolden(t, "history-identified.json"), &golden); err != nil {
			t.Fatal(err)
		}
		rr := doIdentifiedReq(t, h, ctx, token, dt, bytes.NewReader(golden.Cases[0].JSON))
		var ans statewire.BatchAnswer
		var rawAns struct {
			Results []map[string]any `json:"results"`
		}
		if rr.Code != 202 || json.Unmarshal(rr.Body.Bytes(), &ans) != nil || json.Unmarshal(rr.Body.Bytes(), &rawAns) != nil {
			t.Fatalf("golden batch 1 = %d %s", rr.Code, rr.Body.String())
		}
		if len(ans.Results) == 8 && ans.Results[3].Outcome != statewire.OutcomeInvalidDuration {
			t.Fatalf("zero needs invalid_duration (got %+v)", ans.Results[3])
		}
		if ans.Accepted != 3 || ans.Dropped != 5 || len(ans.Results) != 8 {
			t.Fatalf("counts = %+v", ans)
		}
		want := []string{
			statewire.OutcomeOrdinaryOnly, statewire.OutcomeOrdinaryOnly,
			statewire.OutcomeInvalidID, statewire.OutcomeInvalidDuration,
			statewire.OutcomeInvalidDuration, statewire.OutcomeInvalidPath,
			statewire.OutcomeInvalidStart, statewire.OutcomeOrdinaryOnly,
		}
		for i, w := range want {
			r := ans.Results[i]
			if r.Index != i || r.Outcome != w {
				t.Errorf("result %d = %+v, want %s", i, r, w)
			}
			_, hasID := rawAns.Results[i]["historyEventId"]
			_, hasReason := rawAns.Results[i]["reason"]
			if hasID != (w != statewire.OutcomeInvalidID) || hasReason != (w == statewire.OutcomeOrdinaryOnly) || (hasReason && r.Reason != statewire.ReasonNotShared) {
				t.Errorf("result %d key presence: hasID=%v hasReason=%v reason=%q", i, hasID, hasReason, r.Reason)
			}
		}

		// Golden batch 2: identical normalized resend + changed duration conflict.
		rr2 := doIdentifiedReq(t, h, ctx, token, dt, bytes.NewReader(golden.Cases[2].JSON))
		var ans2 statewire.BatchAnswer
		if rr2.Code != 202 || json.Unmarshal(rr2.Body.Bytes(), &ans2) != nil || ans2.Accepted != 1 || ans2.Dropped != 1 ||
			ans2.Results[0].Outcome != statewire.OutcomeOrdinaryOnly || ans2.Results[0].Reason != statewire.ReasonNotShared ||
			ans2.Results[1].Outcome != statewire.OutcomeIDConflict || ans2.Results[1].Reason != "" {
			t.Fatalf("golden batch 2 = %d %+v", rr2.Code, ans2)
		}

		// First-applicable drop precedence + negative/overflow duration + single-strip case-preserved path.
		prec := `{"events":[
			{"historyEventId":"BAD","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":" / ","startedAt":0,"durationUsed":0},
			{"historyEventId":"11111111-1111-4111-8111-111111111111","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":" / ","startedAt":0,"durationUsed":0},
			{"historyEventId":"22222222-2222-4222-8222-222222222222","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":-5,"durationUsed":-1},
			{"historyEventId":"33333333-3333-4333-8333-333333333333","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":10,"durationUsed":-0.1},
			{"historyEventId":"44444444-4444-4444-8444-444444444444","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":"A/1.flac","startedAt":10,"durationUsed":1e400},
			{"historyEventId":"55555555-5555-4555-8555-555555555555","sourceIncarnation":"90e7f809-1a2b-43c4-bb5d-f708192a3b4c","producerBinding":"a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d","path":" //MiXeD\\Case.flac ","startedAt":10,"durationUsed":0.25}
		]}`
		rr3 := doIdentifiedReq(t, h, ctx, token, dt, strings.NewReader(prec))
		var ans3 statewire.BatchAnswer
		_ = json.Unmarshal(rr3.Body.Bytes(), &ans3)
		for i, w := range []string{statewire.OutcomeInvalidID, statewire.OutcomeInvalidPath, statewire.OutcomeInvalidStart,
			statewire.OutcomeInvalidDuration, statewire.OutcomeInvalidDuration, statewire.OutcomeOrdinaryOnly} {
			if ans3.Results[i].Outcome != w {
				t.Errorf("prec %d = %+v, want %s", i, ans3.Results[i], w)
			}
		}
		if useReal {
			if list, err := mstore.ListHistory(ctx, "", 10, 0); err != nil || len(list) != 4 || list[0].Path != "/MiXeD/Case.flac" {
				t.Fatalf("real store = %+v (%v)", list, err)
			}
		} else if n, _ := mstore.HistoryEventCount(ctx); n != 0 {
			t.Fatalf("unexpected legacy fallback: %d rows", n)
		}
	}
	t.Run("portable_fake_store", func(t *testing.T) { run(t, false) })
	if fsutil.SyncsParentDir {
		t.Run("real_store", func(t *testing.T) { run(t, true) })
	}
}

func TestLegacyOverflowAndErrors(t *testing.T) {
	token, dt, srv, mstore := newHistoryTestServer(t)
	ctx := context.Background()
	var sb strings.Builder
	sb.WriteString(`{"events":[`)
	for i := range historyMaxBatchEvents + 5 {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"historyEventId":"4bf2a3b4-c5d6-4e7f-a608-%012d","path":"L/%d.flac","startedAt":%d,"durationUsed":0}`, i+1, i, int64(1765800000000000000)+int64(i))
	}
	sb.WriteString(`]}`)
	resp := doReq(t, srv, http.MethodPost, "/v1/history/batch", token, dt, sb.String())
	var out historyBatchResponse
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != 202 || out.Accepted != historyMaxBatchEvents || out.Dropped != 5 {
		t.Fatalf("legacy 10005 = %d %+v", resp.StatusCode, out)
	}
	if list, err := mstore.ListHistory(ctx, "", 1, 0); err != nil || len(list) != 1 || list[0].HistoryEventID != "" {
		t.Fatalf("legacy leaked historyEventId: %+v (%v)", list, err)
	}
	for _, body := range []string{`{bad`, `{"events":{}}`, `{"events":[` + strings.Repeat(" ", historyMaxBodyBytes) + `]}`} {
		r := doReq(t, srv, http.MethodPost, "/v1/history/batch", token, dt, body)
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Errorf("legacy bad body len=%d -> %d, want 400", len(body), r.StatusCode)
		}
	}
}

type spyHistoryStore struct {
	lastLimit int
	lastAfter int64
}

func (s *spyHistoryStore) InsertHistoryBatch(context.Context, []manifest.PlaybackHistoryRow) error {
	return nil
}
func (s *spyHistoryStore) ListHistory(_ context.Context, _ string, limit int, afterID int64) ([]manifest.HistoryEventOut, error) {
	s.lastLimit, s.lastAfter = limit, afterID
	return nil, nil
}

func TestMixedHistoryFeed(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bridge.db")
	cfg := &config.Config{LibraryRoots: []string{t.TempDir()}, ListenAddress: ":7788", LibraryName: "T"}
	authStore, err := auth.OpenStore(filepath.Join(dir, "tokens.json"))
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := authStore.Mint("test")
	if err != nil {
		t.Fatal(err)
	}
	mstore, err := manifest.OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mstore.Close() })
	srv := New(cfg, authStore, nil, "fp").WithDeviceRegistrar(mstore).WithHistoryStore(mstore)
	dt, otherDT, ctx := "deadbeef", "cafe0123456789ab", context.Background()
	if err := mstore.UpsertDeviceRegistration(ctx, dt, "tok-1", "Desk Phone"); err != nil {
		t.Fatal(err)
	}
	execSQL := func(q string, args ...any) {
		db, err := sql.Open("sqlite", dsn.File(dbPath, "mode=rw&_pragma=busy_timeout(5000)"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	seedIdentified := func(id string, row manifest.PlaybackHistoryRow) {
		if fsutil.SyncsParentDir {
			if _, err := mstore.InsertIdentifiedHistoryBatch(ctx, []manifest.IdentifiedHistoryRow{{
				SourceIncarnation: "90e7f809-1a2b-43c4-bb5d-f708192a3b4c", HistoryEventID: id, ProducerBinding: "a1f8091a-2b3c-44d5-8c6e-08192a3b4c5d", PlaybackHistoryRow: row,
			}}); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := mstore.InsertHistoryBatch(ctx, []manifest.PlaybackHistoryRow{row}); err != nil {
			t.Fatal(err)
		}
		execSQL(`INSERT INTO playback_history_identified (source_incarnation, history_event_id, history_id, payload_digest, outcome, reason) VALUES ('90e7f809-1a2b-43c4-bb5d-f708192a3b4c', ?, (SELECT MAX(id) FROM playback_history), 'v1:test', 'ordinary_only', 'not_shared')`, id)
	}

	id1, id2 := "4bf2a3b4-c5d6-4e7f-a608-a2b3c4d5e6f7", "6db4c5d6-e7f8-4091-882a-c4d5e6f70819"
	seedIdentified(id1, manifest.PlaybackHistoryRow{
		DeviceToken: dt, Path: "Artist/Album/01 Track.flac", StartedAt: 1765800000123456001, DurationUsed: 31.25,
		Codec: "FLAC", VariantID: "v24", IfaceType: "USB-DAC", DeviceName: "Desk DAC", OutputRate: 176400, IsDoP: true,
	})
	dup := manifest.PlaybackHistoryRow{DeviceToken: otherDT, Path: "Artist/Album/02 Track.dsf", StartedAt: 1765432200000000001, DurationUsed: 0}
	if err := mstore.InsertHistoryBatch(ctx, []manifest.PlaybackHistoryRow{dup, dup, {DeviceToken: dt, Path: "Gap/0.flac", StartedAt: 100, DurationUsed: 1}}); err != nil {
		t.Fatal(err)
	}
	execSQL(`DELETE FROM playback_history WHERE path = 'Gap/0.flac'`)
	seedIdentified(id2, manifest.PlaybackHistoryRow{DeviceToken: dt, Path: "Other/05.flac", StartedAt: 1765800000000000000, DurationUsed: 12.5, Codec: "ALAC"})

	resp := doReq(t, srv, http.MethodGet, "/v1/history", token, "", "")
	raw := readBodyString(t, resp)
	var page historyListResponse
	var rawPage struct {
		Events []map[string]any `json:"events"`
	}
	if resp.StatusCode != 200 || json.Unmarshal([]byte(raw), &page) != nil || json.Unmarshal([]byte(raw), &rawPage) != nil || len(page.Events) != 4 || page.NextCursor != 0 {
		t.Fatalf("GET /v1/history = %d %s", resp.StatusCode, raw)
	}
	if page.Events[0].HistoryEventID != id2 || page.Events[3].HistoryEventID != id1 {
		t.Fatalf("identified row lost historyEventId: [0]=%q [3]=%q", page.Events[0].HistoryEventID, page.Events[3].HistoryEventID)
	}
	for _, idx := range []int{1, 2} {
		if _, has := rawPage.Events[idx]["historyEventId"]; has {
			t.Errorf("legacy row %d carried historyEventId", idx)
		}
	}
	if page.Events[3].DeviceID != historyDeviceID(dt) || page.Events[3].DeviceName != "Desk Phone" ||
		page.Events[3].DurationUsed != 31.25 || page.Events[3].OutputTarget == nil || !page.Events[3].OutputTarget.IsDoP {
		t.Fatalf("row fields = %+v", page.Events[3])
	}

	// Exact-multiple paging (4 rows, limit=2 -> full+cursor, full+cursor, empty+0).
	var seen int
	var after int64
	for step := range 3 {
		r := doReq(t, srv, http.MethodGet, fmt.Sprintf("/v1/history?limit=2&after=%d", after), token, "", "")
		var p historyListResponse
		_ = json.NewDecoder(r.Body).Decode(&p)
		r.Body.Close()
		seen += len(p.Events)
		if (step < 2 && (len(p.Events) != 2 || p.NextCursor == 0)) || (step == 2 && (len(p.Events) != 0 || p.NextCursor != 0)) {
			t.Fatalf("step %d: len=%d nextCursor=%d", step, len(p.Events), p.NextCursor)
		}
		after = p.NextCursor
	}
	if seen != 4 {
		t.Fatalf("paged total = %d, want 4", seen)
	}

	// Default 200, clamp 1000, absent/zero after, query validation.
	spy := &spyHistoryStore{}
	spySrv := New(cfg, authStore, nil, "fp").WithHistoryStore(spy)
	for _, tc := range []struct {
		q     string
		limit int
	}{{"", 200}, {"?after=0", 200}, {"?limit=5000", 1000}} {
		r := doReq(t, spySrv, http.MethodGet, "/v1/history"+tc.q, token, "", "")
		r.Body.Close()
		if r.StatusCode != 200 || spy.lastLimit != tc.limit || spy.lastAfter != 0 {
			t.Errorf("GET /v1/history%s -> %d %d/%d", tc.q, r.StatusCode, spy.lastLimit, spy.lastAfter)
		}
	}
	for _, q := range []string{"?limit=0", "?limit=-1", "?limit=abc", "?after=-1", "?after=xyz"} {
		r := doReq(t, srv, http.MethodGet, "/v1/history"+q, token, "", "")
		r.Body.Close()
		if r.StatusCode != 400 {
			t.Errorf("GET /v1/history%s = %d, want 400", q, r.StatusCode)
		}
	}
}
