package admin

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"reflect"
	"testing"
)

// jobsAfterSweep is what GET /api/jobs answers once the last fingerprint sweep
// has left these counts. They are given as JSON, so that the tests here say
// the names on the wire themselves and never take them from the struct.
func jobsAfterSweep(t *testing.T, srv *Server, h http.Handler, sweep, counts string) json.RawMessage {
	t.Helper()
	card := &FingerprintJobState{Enabled: true, Active: true}
	if err := json.Unmarshal([]byte(counts), &card.Last); err != nil {
		t.Fatalf("%s: the counts %s: %v", sweep, counts, err)
	}
	srv.deps.FingerprintState = func() *FingerprintJobState { return card }
	var jobs json.RawMessage
	getJSONOK(t, h, sweep, "/api/jobs", &jobs)
	return jobs
}

// TestASweepSendsKeyRefusedOnlyWhenTheKeyWasRefused holds what GET /api/jobs
// says of a fingerprint sweep (backlog B1824): the field app.js reads, by its
// exact name, after a sweep a refused key ended, and no such field after any
// other.
func TestASweepSendsKeyRefusedOnlyWhenTheKeyWasRefused(t *testing.T) {
	srv, _, _ := newTestServer(t)
	h := srv.Handler()
	for _, tc := range []struct{ name, left, sent string }{
		{"a wrong key",
			`{"candidates":500,"resolved":2,"requeued":1,"keyRefused":"invalid"}`,
			`{"candidates":500,"resolved":2,"requeued":1,"keyRefused":"invalid"}`},
		{"a user key is required",
			`{"candidates":500,"resolved":0,"requeued":0,"keyRefused":"user_key_required"}`,
			`{"candidates":500,"resolved":0,"requeued":0,"keyRefused":"user_key_required"}`},
		{"a wrong user key",
			`{"candidates":500,"resolved":0,"requeued":0,"keyRefused":"user_key_invalid"}`,
			`{"candidates":500,"resolved":0,"requeued":0,"keyRefused":"user_key_invalid"}`},
		{"no refusal",
			`{"candidates":500,"resolved":2,"requeued":1,"keyRefused":""}`,
			`{"candidates":500,"resolved":2,"requeued":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got struct {
				Fingerprint struct {
					Last map[string]any `json:"last"`
				} `json:"fingerprint"`
			}
			if err := json.Unmarshal(jobsAfterSweep(t, srv, h, tc.name, tc.left), &got); err != nil {
				t.Fatal(err)
			}
			var want map[string]any
			if err := json.Unmarshal([]byte(tc.sent), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Fingerprint.Last, want) {
				t.Errorf("GET /api/jobs says %v of the sweep, want %v", got.Fingerprint.Last, want)
			}
		})
	}
}

// fingerprintResultRun renders one /api/jobs answer after another on one page
// and prints the fingerprint card's result line after each.
const fingerprintResultRun = `
const answers = JSON.parse(await (await import("node:fs/promises")).readFile(process.argv[2], "utf8"));
const lines = [];
for (const jobs of answers) {
  renderJobCards(jobs);
  lines.push(el("job-fp-counts").textContent);
}
console.log(JSON.stringify(lines));
`

// TestTheFingerprintCardSaysWhenTheKeyWasRefused runs the shipped
// renderJobCards under node over what GET /api/jobs answers after one sweep
// and then the next (backlog B1824). After a sweep whose key AcoustID had
// refused for every song, the card read "500 examined · 0 identified" and the
// page named no key. It says which of the two keys to look at (backlog B1972),
// a reason this page does not know reads as a wrong application key, and the
// next sweep that meets no refusal shows its counts again.
func TestTheFingerprintCardSaysWhenTheKeyWasRefused(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; this test executes the shipped console source")
	}
	const (
		checkTheKey = "AcoustID refused the application key, so this sweep stopped early. " +
			"Check the AcoustID application key in Settings."
		addTheUserKey   = "AcoustID now asks for a user key, so this sweep stopped early. Add yours in Settings."
		checkTheUserKey = "AcoustID refused the user key, so this sweep stopped early. " +
			"Check the AcoustID user key in Settings."
	)
	sweeps := []struct{ name, left, card string }{
		{"no sweep yet", `null`, "—"},
		{"a sweep with a good key", `{"candidates":500,"resolved":12,"requeued":11}`,
			"500 examined · 12 identified · 11 re-queued"},
		{"a wrong key", `{"candidates":500,"resolved":0,"requeued":0,"keyRefused":"invalid"}`, checkTheKey},
		{"a user key is required", `{"candidates":500,"resolved":3,"requeued":3,"keyRefused":"user_key_required"}`,
			addTheUserKey},
		{"a wrong user key", `{"candidates":500,"resolved":0,"requeued":0,"keyRefused":"user_key_invalid"}`,
			checkTheUserKey},
		{"a reason this page does not know",
			`{"candidates":500,"resolved":0,"requeued":0,"keyRefused":"a later bridge's reason"}`, checkTheKey},
		{"the next sweep, with a good key", `{"candidates":488,"resolved":480,"requeued":479}`,
			"488 examined · 480 identified · 479 re-queued"},
	}
	srv, _, _ := newTestServer(t)
	h := srv.Handler()
	var answers []json.RawMessage
	for _, s := range sweeps {
		answers = append(answers, jobsAfterSweep(t, srv, h, s.name, s.left))
	}
	out := runNodeHarness(t, node, jobsToolStateBase(t)+fingerprintResultRun, answers)
	var got []string
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(sweeps) {
		t.Fatalf("the harness printed %q (err %v), want %d lines", out, err, len(sweeps))
	}
	for i, s := range sweeps {
		if got[i] != s.card {
			t.Errorf("%s: the card reads %q, want %q", s.name, got[i], s.card)
		}
	}
}
