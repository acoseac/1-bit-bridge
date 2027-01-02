package cloudcopy

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// TestMain takes the disk's kind out of these tests: the strict writer refuses
// a directory in memory, which a temp dir is on some hosts, and that refusal is
// internal/atomicwrite's own subject.
func TestMain(m *testing.M) {
	atomicwrite.SetMediumForTest(func(string) error { return nil })
	os.Exit(m.Run())
}

// What the recorded answers hold.
const (
	RecordedName    = "Ada's Mac"
	RecordedGrant   = "ug_dd029e94a14a85ea487f671d0a0b0ec8"
	RecordedCode    = "N4KB-XYTX"
	RecordedSecret  = "EXAMPLE-device-secret-not-a-real-one-000000"
	RecordedToken   = "raw-upload-token-1"
	RecordedURL     = "https://t2e351ff6a2.cloud.example"
	RecordedLibrary = "Ada"
)

// The service's routes.
const (
	PathAsk    = "/v1/upload-grants"
	PathRedeem = "/v1/upload-grants/redeem"
	PathAck    = "/v1/upload-grants/ack"
	PathRevoke = "/v1/upload-grants/revoke"
)

// recordedAnswer is one real answer of the account service beside the request
// it answered: testdata/grant-answers.json, recorded from the service's own
// handlers.
type recordedAnswer struct {
	Name, Method, Path, Request, Response string
	Status                                int
	Headers                               map[string]string
}

func recordedAnswers(t testing.TB) map[string]recordedAnswer {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "grant-answers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var list []recordedAnswer
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	byName := map[string]recordedAnswer{}
	for _, a := range list {
		byName[a.Name] = a
	}
	if len(list) != 20 || len(byName) != 20 {
		t.Fatalf("%d recorded answers under %d names, want 20: every one of them is somebody's test", len(list), len(byName))
	}
	return byName
}

// Asked is one request as the service saw it.
type Asked struct {
	Path string
	Body map[string]any
}

// Script is an account service on TLS that answers as a test wrote it down. A
// request nobody planned an answer for fails the test.
type Script struct {
	*httptest.Server
	t        testing.TB
	recorded map[string]recordedAnswer

	mu    sync.Mutex
	plan  map[string][]http.HandlerFunc // by path, in order; the last one stays
	asked []Asked
	hears func(request string) // told of each request before its answer
}

// NewScript starts a service that nobody has written an answer for yet.
func NewScript(t testing.TB) *Script {
	t.Helper()
	s := &Script{t: t, recorded: recordedAnswers(t), plan: map[string][]http.HandlerFunc{}}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func (s *Script) serve(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	a := Asked{Path: r.URL.Path}
	if err := json.Unmarshal(data, &a.Body); err != nil || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		s.t.Errorf("%s %s: no POST of a JSON object", r.Method, r.URL.Path)
	}
	s.mu.Lock()
	s.asked = append(s.asked, a)
	if s.hears != nil {
		s.hears(path.Base(a.Path))
	}
	var answer http.HandlerFunc
	if plan := s.plan[a.Path]; len(plan) > 0 {
		answer = plan[0]
		if len(plan) > 1 {
			s.plan[a.Path] = plan[1:]
		}
	}
	s.mu.Unlock()
	if answer == nil {
		s.t.Errorf("a request to %s, which this test does not expect", a.Path)
		http.Error(w, "", http.StatusTeapot)
		return
	}
	r.Body = io.NopCloser(strings.NewReader(string(data)))
	answer(w, r)
}

// Trusting is the transport production asks through, with the script's
// certificate for its one root.
func (s *Script) Trusting() *http.Transport {
	by := transport()
	by.TLSClientConfig = &tls.Config{RootCAs: s.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
	return by
}

// Hears has what told of each request, by its path's last element, as it
// arrives.
func (s *Script) Hears(what func(request string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hears = what
}

// On plans the next answers of path, in place of what was planned before; the
// last one stays.
func (s *Script) On(path string, answers ...http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plan[path] = answers
}

// Answer plans recorded answers by their names, each on the path it was
// recorded on: in place of what that path had, in the order given.
func (s *Script) Answer(names ...string) {
	s.t.Helper()
	byPath := map[string][]http.HandlerFunc{}
	for _, name := range names {
		byPath[s.need(name).Path] = append(byPath[s.need(name).Path], s.Recorded(name))
	}
	for path, answers := range byPath {
		s.On(path, answers...)
	}
}

func (s *Script) need(name string) recordedAnswer {
	s.t.Helper()
	a, ok := s.recorded[name]
	if !ok {
		s.t.Fatalf("no answer was recorded under %q", name)
	}
	return a
}

// Recorded answers a request as the service answered the recorded one, and
// holds the request to the members that one had. Of swaps each pair is a word of that
// answer and what stands in its place.
func (s *Script) Recorded(name string, swaps ...string) http.HandlerFunc {
	s.t.Helper()
	a := s.need(name)
	var want map[string]any
	if err := json.Unmarshal([]byte(a.Request), &want); err != nil {
		s.t.Fatal(err)
	}
	_, wrong := want["nam"] // the body that was refused: no request of this bridge's is like it
	said := s.Said(name, swaps...)
	return func(w http.ResponseWriter, r *http.Request) {
		var got map[string]any
		_ = json.NewDecoder(r.Body).Decode(&got)
		if !wrong && !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
			s.t.Errorf("%s: the body has the members %v, the recorded one %v", a.Path, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
		}
		said(w, r)
	}
}

// Said is that answer alone, for a request that it was not recorded to.
func (s *Script) Said(name string, swaps ...string) http.HandlerFunc {
	s.t.Helper()
	a := s.need(name)
	return Raw(a.Status, a.Headers, strings.NewReplacer(swaps...).Replace(a.Response))
}

// Raw answers with what a test wrote itself.
func Raw(status int, headers map[string]string, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// Lost takes the request and never answers it: the connection breaks.
func Lost(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

// Held takes a request and answers it only once let go, with the answer of
// then, or never where the bridge has given the request up before.
type Held struct {
	Here chan struct{} // closed once the request is here
	Go   chan struct{}
	then http.HandlerFunc
	once sync.Once
}

// NewHeld is a held answer, for a request whose body was read.
func NewHeld(then http.HandlerFunc) *Held {
	return &Held{Here: make(chan struct{}), Go: make(chan struct{}), then: then}
}

func (h *Held) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.once.Do(func() { close(h.Here) })
	select {
	case <-h.Go:
		h.then(w, r)
	case <-r.Context().Done():
		panic(http.ErrAbortHandler)
	}
}

// Hold plans a held answer on path.
func (s *Script) Hold(path string, then http.HandlerFunc) *Held {
	h := NewHeld(then)
	s.On(path, h.ServeHTTP)
	return h
}

// Asked is every request so far, in order.
func (s *Script) Asked() []Asked {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// Paths is the last element of each request's path, "upload-grants" for the
// asking.
func (s *Script) Paths() []string {
	var out []string
	for _, a := range s.Asked() {
		out = append(out, path.Base(a.Path))
	}
	return out
}

// Forget empties the list of requests.
func (s *Script) Forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = nil
}

// giveUp bounds a wait for something that comes at once in a healthy run.
const giveUp = 30 * time.Second

// Within waits for c, and fails the test with what where it does not come.
func Within[T any](t testing.TB, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(giveUp):
		t.Fatalf("%s did not come", what)
	}
	panic("unreachable")
}

// Hands is the clock the tests hold: it stands still until a test lets the
// goroutine's wait pass.
type Hands struct {
	waits chan time.Duration // each wait, as the goroutine comes to it

	mu   sync.Mutex
	now  time.Time
	due  chan time.Time      // the last wait's
	free func(time.Duration) // told of each wait, which then passes at once; nil for waits that are held

	look  chan time.Time // the wait before the next look at the pairings, which Free lets none pass of; nil for none
	every time.Duration  // and how long it is

	patient chan Patience // where given, the longest waits of whoever presses or asks; nil for real ones
}

// Patience is the longest that one call waits for what comes of its press or its question.
type Patience struct {
	Most time.Duration
	Over chan<- time.Time // ends it
}

// NewHands is ten minutes before the recorded code runs out.
func NewHands() *Hands {
	return &Hands{now: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), waits: make(chan time.Duration, 1024)}
}

// Now is the time the hands show.
func (h *Hands) Now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

// Move lets time go by with no wait ending.
func (h *Hands) Move(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.now = h.now.Add(d)
}

// Free has every wait pass at once from now on, the hands moving by as much, but for
// the wait for a press. each is told of it before that, on the goroutine that waits.
// With nil the waits are held again.
func (h *Hands) Free(each func(time.Duration)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.free = each
}

// after is the clock's wait for d.
func (h *Hands) after(d time.Duration) (<-chan time.Time, func() bool) {
	due := make(chan time.Time, 1)
	h.mu.Lock()
	free := h.free
	h.mu.Unlock()
	if free != nil && d != idle {
		free(d)
		h.Move(d)
		due <- h.Now()
		return due, func() bool { return true }
	}
	h.mu.Lock()
	h.due = due
	h.mu.Unlock()
	h.waits <- d
	return due, func() bool { return true }
}

// tick is the clock's wait for d before the next look at the pairings, which Rig.Look ends.
func (h *Hands) tick(d time.Duration) (<-chan time.Time, func() bool) {
	due := make(chan time.Time, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.look, h.every = due, d
	return due, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.look == due {
			h.look = nil
		}
		return true
	}
}

// Patient holds the longest wait of whoever presses or asks from now on: each comes out of the
// channel as its call begins to wait, and ends by the test alone.
func (h *Hands) Patient() <-chan Patience {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.patient = make(chan Patience, 16)
	return h.patient
}

// most is the clock's longest wait, of d, for what comes of a press or a question.
func (h *Hands) most(d time.Duration) (<-chan time.Time, func() bool) {
	h.mu.Lock()
	patient := h.patient
	h.mu.Unlock()
	if patient == nil {
		return wallClock().most(d)
	}
	over := make(chan time.Time, 1)
	patient <- Patience{d, over}
	return over, func() bool { return true }
}

// Rig is a bridge's sign-in on a directory of its own, before a scripted
// service and a clock the test holds.
type Rig struct {
	t      testing.TB
	Dir    string
	Script *Script
	Hands  *Hands
	Reach  func(*http.Transport) // where given, has the job's transport find a library
	By     Caller                // who presses and reads in what is below: the console, unless a test says otherwise
	Paired string                // the file of the paired devices, in a directory of its own
	Phones *auth.Store           // and the bridge's view of it, a new one at each Start
	Job    *Job
	stop   func()

	through func(http.RoundTripper) http.RoundTripper // where given, what the job's requests go through
	missing func(context.Context) error               // Missing
}

// NewRig starts nothing yet.
func NewRig(t testing.TB) *Rig {
	t.Helper()
	r := &Rig{t: t, Dir: t.TempDir(), Script: NewScript(t), Hands: NewHands(), By: Console(), Paired: filepath.Join(t.TempDir(), "tokens.json"), stop: func() {}}
	r.devices()
	return r
}

// devices opens the paired devices, as a bridge's start does before that of the job.
func (r *Rig) devices() {
	r.t.Helper()
	phones, err := auth.OpenStore(r.Paired)
	if err != nil {
		r.t.Fatal(err)
	}
	r.Phones = phones
}

// Start starts a job on the rig's directory, ending the one before it first,
// as a bridge's stop or its crash does: a job whose context has ended writes
// nothing more, so the next one finds the file as that moment left it.
func (r *Rig) Start() *Job {
	r.t.Helper()
	r.Stop()
	r.devices()
	for len(r.Hands.waits) > 0 {
		<-r.Hands.waits
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	by := r.Script.Trusting()
	if r.Reach != nil {
		r.Reach(by)
	}
	asks := http.RoundTripper(by)
	if r.through != nil {
		asks = r.through(by)
	}
	job := r.begin(ctx, func() { close(ended) }, newClient(r.Script.URL, asks))
	r.Job, r.stop = job, func() {
		cancel()
		Within(r.t, ended, "the word that the job has ended")
		Within(r.t, job.Done(), "the job's end")
	}
	r.t.Cleanup(r.Stop)
	return job
}

// Stop ends the job, once.
func (r *Rig) Stop() {
	stop := r.stop
	r.stop = func() {}
	stop()
}

// Waits requires that the goroutine's next wait is of want.
func (r *Rig) Waits(want time.Duration) {
	r.t.Helper()
	if got := Within(r.t, r.Hands.waits, "the job's next wait"); got != want {
		r.t.Fatalf("the job waits %v, want %v; it has asked %v and says %+v", got, want, r.Script.Paths(), r.As(r.By).Status())
	}
}

// Late is for a press that comes after an answer of the account service and before the job
// reads it, from the next start on: on has do done there with the next answer on path.
func (r *Rig) Late() (on func(path string, do func())) {
	late := &pressingTransport{}
	r.through = func(by http.RoundTripper) http.RoundTripper { late.base = by; return late }
	return late.on
}

// Next is Waits for a goroutine that may have rested before that.
func (r *Rig) Next(want time.Duration) {
	r.t.Helper()
	for got := idle; got == idle; {
		if got = Within(r.t, r.Hands.waits, "the job's next wait"); got != idle && got != want {
			r.t.Fatalf("the job waits %v, want %v; it has asked %v", got, want, r.Script.Paths())
		}
	}
}

// Rests requires that the goroutine now waits for a press alone.
func (r *Rig) Rests() { r.t.Helper(); r.Waits(idle) }

// Pass lets the wait the goroutine is in go by, of d.
func (r *Rig) Pass(d time.Duration) {
	r.Hands.Move(d)
	r.Hands.mu.Lock()
	defer r.Hands.mu.Unlock()
	r.Hands.due <- r.Hands.now
}

// Asks requires that exactly these routes were asked since the last look.
func (r *Rig) Asks(want ...string) {
	r.t.Helper()
	if got := r.Script.Paths(); !slices.Equal(got, want) {
		r.t.Fatalf("the bridge asked %v, want %v", got, want)
	}
	r.Script.Forget()
}

// Is requires a state, with a reason or none.
func (r *Rig) Is(state, reason string) Status {
	r.t.Helper()
	st := r.As(r.By).Status()
	if st.State != state || st.Reason != reason {
		r.t.Fatalf("the status is %q for %q, want %q for %q: %+v", st.State, st.Reason, state, reason, st)
	}
	return st
}

// File is the sign-in's file as it stands, nil for none.
func (r *Rig) File() map[string]any {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.Dir, FileName))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		r.t.Fatalf("the file is no JSON object: %v", err)
	}
	return out
}

// Step is the file's step, "" for no file.
func (r *Rig) Step() string { return stepIn(r.Dir) }

// stepIn is Step for any goroutine: it ends no test.
func stepIn(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if os.IsNotExist(err) {
		return ""
	}
	var f struct{ Step string }
	if err != nil || json.Unmarshal(data, &f) != nil {
		return "unreadable"
	}
	return f.Step
}

// SignIn presses the button, which has to be taken.
func (r *Rig) SignIn() {
	r.t.Helper()
	if st, err := r.As(r.By).SignIn(RecordedName); err != nil || st.State != StateAsking {
		r.t.Fatalf("the sign-in: %v, %+v", err, st)
	}
}

// ToWaiting signs in as far as the code, with nobody having decided.
func (r *Rig) ToWaiting() {
	r.t.Helper()
	r.Start()
	r.Rests()
	r.Script.Answer("ask")
	r.SignIn()
	r.Waits(5 * time.Second)
	r.Asks("upload-grants")
}

// ToActive signs in the whole way.
func (r *Rig) ToActive() {
	r.t.Helper()
	r.ToWaiting()
	r.Script.Answer("redeem, approved", "ack")
	r.Pass(5 * time.Second)
	r.Rests()
	r.Asks("redeem", "ack")
	r.Is(StateSignedIn, "")
}
