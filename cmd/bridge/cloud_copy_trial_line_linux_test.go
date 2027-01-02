package main

// The line between the two bridges of the trial, and the account service.
//
// Home's process has HTTPS_PROXY and SSL_CERT_FILE in its environment, so all
// that it asks comes here: a proxy that answers CONNECT for two names, ends the
// TLS of both with certificates of an authority that Home trusts, and plays the
// account service itself. The library it reaches as a web server in front of it
// would, over a connection of its own, so it knows each request, and a trial can
// have it act on one of them.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	trialService = "cloud.1-bit.app"      // the one address that Home asks for its sign-in
	trialLibrary = "ada.library.example"  // a name that is nobody's (RFC 2606)
	trialAnswers = 64 << 20               // the most of an answer that the line holds
	trialCutSaid = "the trial's line cut" // what the library's side of a cut request is told
)

// trialLine is the proxy.
type trialLine struct {
	r         *trialRig
	address   string // where Home finds it
	authority string // the file with the authority that Home trusts
	up        *http.Transport
	pace      trialPace
	doors     map[string]*trialDoor

	mu      sync.Mutex
	down    bool
	refused []string       // what was asked of it beyond the two names
	tries   map[string]int // how often each of the two was asked for
	open    map[*trialConn]bool
	to      string // where Library serves
	pin     []byte // its certificate
	asks    []*trialAsk
	classes map[string]int
	faults  []*trialFault
	names   map[string]string // the path of each file of each session, by session and file id
	passed  map[string]int64  // the bytes of each path that Library was sent
	created map[string]int    // how often each path was asked to be taken
}

// trialPace is how fast and how late the line is, each way. The zero one is as
// fast as the machine.
type trialPace struct {
	perSecond int64 // bytes
	delay     time.Duration
}

func newTrialLine(r *trialRig, pace trialPace) *trialLine {
	r.t.Helper()
	l := &trialLine{r: r, pace: pace, authority: filepath.Join(r.dir, "authority.pem"), open: map[*trialConn]bool{}, classes: map[string]int{},
		names: map[string]string{}, passed: map[string]int64{}, created: map[string]int{}, doors: map[string]*trialDoor{}, tries: map[string]int{}}
	l.up = &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // it is Library's own, and compared with the one on Library's disk
			VerifyConnection: func(s tls.ConnectionState) error {
				l.mu.Lock()
				defer l.mu.Unlock()
				if len(s.PeerCertificates) == 0 || !bytes.Equal(s.PeerCertificates[0].Raw, l.pin) {
					return errors.New("this is not Library's certificate")
				}
				return nil
			},
		},
		ForceAttemptHTTP2: true,
	}
	quiet := log.New(io.Discard, "", 0) // a line that is cut is no news here
	identity := trialIdentity(r, l.authority)
	for name, handler := range map[string]http.HandlerFunc{trialService: l.service, trialLibrary: l.library} {
		door := &trialDoor{conns: make(chan net.Conn), closed: make(chan struct{})}
		l.doors[name] = door
		s := &http.Server{Handler: handler, ErrorLog: quiet, TLSConfig: &tls.Config{Certificates: []tls.Certificate{identity(name)}},
			ConnContext: func(ctx context.Context, c net.Conn) context.Context {
				return context.WithValue(ctx, trialConnKey{}, c.(*tls.Conn).NetConn())
			}}
		l.serve(func() error { return s.ServeTLS(door, "", "") }, s.Close)
	}
	front := trialLoopback(r.t)
	l.address = front.Addr().String()
	s := &http.Server{Handler: http.HandlerFunc(l.connect), ErrorLog: quiet}
	l.serve(func() error { return s.Serve(front) }, s.Close)
	r.t.Cleanup(l.up.CloseIdleConnections)
	return l
}

// serve runs one of the line's servers until the trial is over.
func (l *trialLine) serve(run, end func() error) {
	over := make(chan struct{})
	go func() {
		_ = run()
		close(over)
	}()
	l.r.t.Cleanup(func() {
		l.cutAll()
		_ = end()
		<-over
	})
}

// trialIdentity makes an authority, writes its certificate to file, and returns
// what makes a certificate of it for a name.
func trialIdentity(r *trialRig, file string) func(name string) tls.Certificate {
	r.t.Helper()
	sign := func(serial int64, name string, parent *x509.Certificate, by *ecdsa.PrivateKey) ([]byte, *x509.Certificate, *ecdsa.PrivateKey) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			r.t.Fatal(err)
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour), BasicConstraintsValid: true}
		if parent == nil {
			c.IsCA, c.KeyUsage, parent, by = true, x509.KeyUsageCertSign, c, key
		} else {
			c.DNSNames, c.KeyUsage, c.ExtKeyUsage = []string{name}, x509.KeyUsageDigitalSignature, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		}
		der, err := x509.CreateCertificate(rand.Reader, c, parent, &key.PublicKey, by)
		if err != nil {
			r.t.Fatal(err)
		}
		return der, c, key
	}
	root, authority, key := sign(1, "The trial's authority", nil, nil)
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: root}), 0o644); err != nil {
		r.t.Fatal(err)
	}
	return func(name string) tls.Certificate {
		der, _, own := sign(time.Now().UnixNano(), name, authority, key)
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: own}
	}
}

// trialDoor is the listener of one of the two names: it hands on the
// connections that the proxy has been asked to make to it.
type trialDoor struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (d *trialDoor) Accept() (net.Conn, error) {
	select {
	case c := <-d.conns:
		return c, nil
	case <-d.closed:
		return nil, net.ErrClosed
	}
}

func (d *trialDoor) Close() error {
	d.once.Do(func() { close(d.closed) })
	return nil
}

func (d *trialDoor) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

type trialConnKey struct{}

// connect is the proxy's front. What is not one of the two names gets a refusal
// and is written down.
func (l *trialLine) connect(w http.ResponseWriter, r *http.Request) {
	name, port, _ := net.SplitHostPort(r.Host)
	door := l.doors[name]
	if r.Method != http.MethodConnect || port != "443" || door == nil {
		l.mu.Lock()
		l.refused = append(l.refused, r.Method+" "+cmp.Or(r.Host, r.URL.Host))
		l.mu.Unlock()
		http.Error(w, "this proxy leads to two names alone", http.StatusForbidden)
		return
	}
	raw, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		l.r.finds("the proxy cannot take a connection over: %v", err)
		return
	}
	_ = raw.SetDeadline(time.Time{})
	conn := &trialConn{Conn: raw, raw: raw, l: l, free: make(chan struct{})}
	close(conn.free)
	l.mu.Lock()
	l.tries[name]++
	down := l.down
	if !down {
		l.open[conn] = true
	}
	l.mu.Unlock()
	if down || buf.Reader.Buffered() > 0 {
		conn.cut()
		return
	}
	if _, err := io.WriteString(raw, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		conn.cut()
		return
	}
	if l.pace != (trialPace{}) {
		conn.Conn = l.slowly(raw)
	}
	select {
	case door.conns <- conn:
	case <-door.closed:
		conn.cut()
	}
}

// trialConn is one connection of Home's. cut ends it as a broken line does, and
// stall has it pass nothing more without an end.
type trialConn struct {
	net.Conn
	raw  net.Conn
	l    *trialLine
	mu   sync.Mutex
	free chan struct{} // closed while bytes pass
	gone atomic.Bool
}

func (c *trialConn) cut() {
	if c.gone.Swap(true) {
		return
	}
	if t, ok := c.raw.(*net.TCPConn); ok {
		_ = t.SetLinger(0) // the other end hears of it at once, and not of an end that was meant
	}
	_ = c.Close()
}

func (c *trialConn) Close() error {
	c.l.mu.Lock()
	delete(c.l.open, c)
	c.l.mu.Unlock()
	c.letPass()
	err := c.Conn.Close()
	_ = c.raw.Close()
	return err
}

func (c *trialConn) stall() {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.free:
		c.free = make(chan struct{})
	default:
	}
}

func (c *trialConn) letPass() {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.free:
	default:
		close(c.free)
	}
}

func (c *trialConn) waits() {
	c.mu.Lock()
	free := c.free
	c.mu.Unlock()
	<-free
}

func (c *trialConn) Read(p []byte) (int, error) {
	c.waits()
	n, err := c.Conn.Read(p)
	c.waits()
	return n, err
}

func (c *trialConn) Write(p []byte) (int, error) {
	c.waits()
	return c.Conn.Write(p)
}

// slowly is the near end of a pipe whose far end is raw, with the line's pace
// between the two, each way.
func (l *trialLine) slowly(raw net.Conn) net.Conn {
	if t, ok := raw.(*net.TCPConn); ok {
		_ = t.SetReadBuffer(32 << 10) // what waits for the line waits at its sender
		_ = t.SetWriteBuffer(32 << 10)
	}
	near, far := net.Pipe()
	up, down := make(chan trialLate, 1024), make(chan trialLate, 1024)
	go l.pace.takes(raw, up)
	go trialGives(far, up)
	go l.pace.takes(far, down)
	go trialGives(raw, down)
	return near
}

// trialLate is a piece on its way, and when it is there.
type trialLate struct {
	data []byte
	due  time.Time
}

// takes reads from one end as fast as the line is, until that end is gone.
func (p trialPace) takes(from net.Conn, way chan<- trialLate) {
	defer close(way)
	defer from.Close()
	free := time.Now()
	for {
		piece := make([]byte, 1400)
		n, err := from.Read(piece)
		if n > 0 {
			if now := time.Now(); free.Before(now) {
				free = now
			}
			if p.perSecond > 0 {
				free = free.Add(time.Duration(int64(n) * int64(time.Second) / p.perSecond))
			}
			time.Sleep(time.Until(free))
			way <- trialLate{piece[:n], free.Add(p.delay)}
		}
		if err != nil {
			return
		}
	}
}

// trialGives hands each piece to the other end once it is there.
func trialGives(to net.Conn, way <-chan trialLate) {
	defer to.Close()
	for one := range way {
		time.Sleep(time.Until(one.due))
		if _, err := to.Write(one.data); err != nil {
			break
		}
	}
	for range way { // nothing waits for a reader that is gone
	}
}

// leadsTo has the line lead to Library where it serves now.
func (l *trialLine) leadsTo(address, certificate string) {
	l.r.t.Helper()
	raw, err := os.ReadFile(certificate)
	if err != nil {
		l.r.t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		l.r.t.Fatal("Library has no certificate")
	}
	l.mu.Lock()
	l.to, l.pin = address, block.Bytes
	l.mu.Unlock()
	l.up.CloseIdleConnections()
}

// cutAll cuts every connection that there is.
func (l *trialLine) cutAll() {
	l.mu.Lock()
	var all []*trialConn
	for c := range l.open {
		all = append(all, c)
	}
	l.mu.Unlock()
	for _, c := range all {
		c.cut()
	}
}

// breaks cuts the line, and it stays cut until it is mended.
func (l *trialLine) breaks() {
	l.mu.Lock()
	l.down = true
	l.mu.Unlock()
	l.cutAll()
}

func (l *trialLine) mend() {
	l.mu.Lock()
	l.down = false
	l.mu.Unlock()
}

// trialAsk is one request that Home put to the library, and what came of it.
type trialAsk struct {
	l      *trialLine
	conn   *trialConn
	gone   <-chan struct{} // closed once Home's end of it is
	header http.Header
	body   io.Reader

	N                   int    // its place among those of its class, from 1
	Class, Method, Path string // the class is what the route is for
	Session, File, Name string // of a chunk: the session, the file's id there and its path
	Offset, Length      int64
	At                  time.Time

	// What follows is under the line's lock.
	passed int64 // the bytes of its body that went on
	status int   // the library's answer, 0 for none
	heard  bool  // that answer went on to Home whole

	answer []byte
	cutAt  int64 // how much of the answer goes on before the cut, -1 for all of it
}

// trialFault is what the line does to some requests. Each step may hold the
// request, change it or cut the line.
type trialFault struct {
	on     func(*trialAsk) bool
	times  int                    // on how many requests, 0 for one, -1 for all
	ask    func(*trialAsk)        // before it goes on to the library
	passes func(*trialAsk, int64) // with each part of its body that went on, and how much that is by now
	answer func(*trialAsk)        // once the library has answered, before Home hears of it
}

func (l *trialLine) fault(f trialFault) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f.times == 0 {
		f.times = 1
	}
	l.faults = append(l.faults, &f)
}

// heal takes every fault off that is left.
func (l *trialLine) heal() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.faults = nil
}

// trialOn is the nth request of a class, counted from now, 0 for each.
func (l *trialLine) trialOn(class string, nth int) func(*trialAsk) bool {
	l.mu.Lock()
	from := l.classes[class]
	l.mu.Unlock()
	return func(a *trialAsk) bool { return a.Class == class && (nth == 0 || a.N == from+nth) }
}

// cut cuts the line that the request came by.
func (a *trialAsk) cut() { a.conn.cut() }

// stands ends the handler where the request's line is gone: nothing more of it
// reaches Home.
func (a *trialAsk) stands() {
	if a.conn.gone.Load() {
		panic(http.ErrAbortHandler)
	}
}

// whole reads the request's body to its end, so that a fault can change it.
func (a *trialAsk) whole() []byte {
	raw, err := io.ReadAll(a.body)
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	a.body = bytes.NewReader(raw)
	return raw
}

// spoilsDigest has a create name a digest for one of its files that is not that
// of its bytes.
func (a *trialAsk) spoilsDigest(name string) {
	var all struct {
		Files []map[string]any `json:"files"`
	}
	if err := json.Unmarshal(a.whole(), &all); err != nil {
		a.l.r.finds("a create that is no JSON: %v", err)
		return
	}
	spoiled := false
	for _, one := range all.Files {
		if digest, ok := one["digest"].(string); ok && one["path"] == name {
			one["digest"] = digest[1:] + digest[:1]
			spoiled = one["digest"] != digest
		}
	}
	raw, err := json.Marshal(all)
	if err != nil || !spoiled {
		a.l.r.finds("the trial spoils no digest of %q: %v", name, err)
		return
	}
	a.body = bytes.NewReader(raw)
}

// trialGate holds a request until the trial lets it go, or Home gives it up.
type trialGate struct {
	came, open chan struct{}
	once, free sync.Once
}

func newTrialGate() *trialGate {
	return &trialGate{came: make(chan struct{}), open: make(chan struct{})}
}

func (g *trialGate) hold(a *trialAsk) {
	g.once.Do(func() { close(g.came) })
	select {
	case <-g.open:
	case <-a.gone:
		panic(http.ErrAbortHandler)
	}
}

func (g *trialGate) reached() bool {
	select {
	case <-g.came:
		return true
	default:
		return false
	}
}

func (g *trialGate) letGo() { g.free.Do(func() { close(g.open) }) }

// trialRoutes is what each route of the library is for.
var trialRoutes = []struct {
	class, method string
	path          *regexp.Regexp
}{
	{"capacity", http.MethodGet, regexp.MustCompile(`^/v1/uploads/capacity$`)},
	{"check", http.MethodPost, regexp.MustCompile(`^/v1/uploads/check$`)},
	{"create", http.MethodPost, regexp.MustCompile(`^/v1/uploads/sessions$`)},
	{"list", http.MethodGet, regexp.MustCompile(`^/v1/uploads/sessions$`)},
	{"session", http.MethodGet, regexp.MustCompile(`^/v1/uploads/sessions/([^/]+)$`)},
	{"end", http.MethodDelete, regexp.MustCompile(`^/v1/uploads/sessions/([^/]+)$`)},
	{"chunk", http.MethodPut, regexp.MustCompile(`^/v1/uploads/sessions/([^/]+)/files/([^/]+)$`)},
	{"commit", http.MethodPost, regexp.MustCompile(`^/v1/uploads/sessions/([^/]+)/commit$`)},
}

// note writes a request down and finds what the line is to do to it.
func (l *trialLine) note(a *trialAsk) trialFault {
	a.Class = "other"
	for _, one := range trialRoutes {
		if m := one.path.FindStringSubmatch(a.Path); m != nil && one.method == a.Method {
			m = append(m, "", "")
			a.Class, a.Session, a.File = one.class, m[1], m[2]
			break
		}
	}
	if a.Class == "other" {
		l.r.finds("Home asked the library for something else than a copy needs: %s %s", a.Method, a.Path)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	a.Name = l.names[a.Session+"/"+a.File]
	l.classes[a.Class]++
	a.N = l.classes[a.Class]
	l.asks = append(l.asks, a)
	for _, f := range l.faults {
		if f.times != 0 && (f.on == nil || f.on(a)) {
			f.times--
			return *f
		}
	}
	return trialFault{}
}

// trialBody is the body of a request on its way to the library.
type trialBody struct {
	a *trialAsk
	f trialFault
}

func (b *trialBody) Read(p []byte) (int, error) {
	if b.a.conn.gone.Load() {
		return 0, errors.New(trialCutSaid)
	}
	n, err := b.a.body.Read(p)
	if n > 0 {
		b.a.l.mu.Lock()
		b.a.passed += int64(n)
		passed := b.a.passed
		if b.a.Class == "chunk" {
			b.a.l.passed[b.a.Name] += int64(n)
		}
		b.a.l.mu.Unlock()
		if b.f.passes != nil {
			b.f.passes(b.a, passed)
			if b.a.conn.gone.Load() {
				return 0, errors.New(trialCutSaid)
			}
		}
	}
	return n, err
}

// library passes one request on and its answer back.
func (l *trialLine) library(w http.ResponseWriter, r *http.Request) {
	conn := r.Context().Value(trialConnKey{}).(*trialConn)
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	a := &trialAsk{l: l, conn: conn, gone: r.Context().Done(), header: r.Header.Clone(), body: r.Body, Method: r.Method, Path: r.URL.Path,
		Offset: offset, Length: max(r.ContentLength, 0), At: time.Now(), cutAt: -1}
	f := l.note(a)
	if a.Class == "create" {
		l.takes(a.whole())
	}
	if f.ask != nil {
		f.ask(a)
		a.stands()
	}
	var body io.Reader
	length := r.ContentLength
	if length != 0 {
		if changed, ok := a.body.(*bytes.Reader); ok {
			length = int64(changed.Len())
		}
		body = &trialBody{a, f}
	}
	l.mu.Lock()
	to := l.to
	l.mu.Unlock()
	on, err := http.NewRequestWithContext(r.Context(), r.Method, "https://"+to+r.URL.RequestURI(), body)
	if err != nil {
		l.r.finds("a request that cannot go on: %v", err)
		panic(http.ErrAbortHandler)
	}
	on.Header, on.Host, on.ContentLength = a.header, r.Host, length
	resp, err := l.up.RoundTrip(on)
	if err == nil {
		a.answer, err = io.ReadAll(io.LimitReader(resp.Body, trialAnswers))
		_ = resp.Body.Close()
	}
	a.stands()
	if err != nil {
		// A web server whose library does not answer says so itself.
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "<html><body>The server behind this one does not answer.</body></html>")
		return
	}
	l.mu.Lock()
	a.status = resp.StatusCode
	l.mu.Unlock()
	if a.Class == "create" && a.status == http.StatusCreated || a.Class == "session" && a.status == http.StatusOK {
		l.learns(a.answer)
	}
	if f.answer != nil {
		f.answer(a)
		a.stands()
	}
	for k, v := range resp.Header {
		if k != "Content-Length" && k != "Connection" {
			w.Header()[k] = v
		}
	}
	if a.cutAt == 0 {
		a.cut()
		panic(http.ErrAbortHandler)
	}
	if len(a.answer) > 0 || a.status != http.StatusNoContent {
		w.Header().Set("Content-Length", strconv.Itoa(len(a.answer)))
	}
	w.WriteHeader(a.status)
	if a.cutAt > 0 {
		_, _ = w.Write(a.answer[:min(a.cutAt, int64(len(a.answer)))])
		_ = http.NewResponseController(w).Flush()
		a.cut()
		panic(http.ErrAbortHandler)
	}
	if len(a.answer) > 0 {
		_, err = w.Write(a.answer)
	}
	if err == nil {
		err = http.NewResponseController(w).Flush() // what the line still has was not heard
	}
	l.mu.Lock()
	a.heard = err == nil
	l.mu.Unlock()
}

// takes notes the files that a session is asked to take.
func (l *trialLine) takes(body []byte) {
	var got struct{ Files []struct{ Path string } }
	if err := json.Unmarshal(body, &got); err != nil {
		l.r.finds("a create that is no JSON: %v", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, one := range got.Files {
		l.created[one.Path]++
	}
}

// learns notes which file of a session has which id.
func (l *trialLine) learns(answer []byte) {
	var got struct {
		ID    string
		Files []struct{ ID, Path string }
	}
	if err := json.Unmarshal(answer, &got); err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, one := range got.Files {
		l.names[got.ID+"/"+one.ID] = one.Path
	}
}

// asked are the requests of a class so far, all of them for "".
func (l *trialLine) asked(class string) (of []trialAsk) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.asks {
		if class == "" || a.Class == class {
			of = append(of, trialAsk{N: a.N, Class: a.Class, Method: a.Method, Path: a.Path, Session: a.Session, File: a.File, Name: a.Name,
				Offset: a.Offset, Length: a.Length, At: a.At, passed: a.passed, status: a.status, heard: a.heard})
		}
	}
	return of
}

func (l *trialLine) tail(n int) string {
	var b strings.Builder
	all := l.asked("")
	for _, a := range all[max(0, len(all)-n):] {
		fmt.Fprintf(&b, "  %s %s %d: at %d of %q, %d of %d bytes went on, answer %d, heard %v\n",
			a.At.Format("15:04:05.000"), a.Class, a.N, a.Offset, a.Name, a.passed, a.Length, a.status, a.heard)
	}
	return b.String()
}

// sent is how many bytes of each path went on to the library.
func (l *trialLine) sent() map[string]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	all := map[string]int64{}
	for name := range l.created {
		all[name] = 0
	}
	for name, n := range l.passed {
		all[name] = n
	}
	return all
}

// tried is how often Home asked the proxy for a connection to a name.
func (l *trialLine) tried(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tries[name]
}

// strangers are the names beside the two that the proxy was asked for.
func (l *trialLine) strangers() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.refused)
}

// trialAccount plays the account service, in the answers that it really gave
// (internal/cloudcopy/testdata/grant-answers.json), with ids, times and tokens
// of this run. It outlives Home's process, as the service does.
type trialAccount struct {
	r        *trialRig
	recorded map[string]trialRecorded

	mu     sync.Mutex
	grants []*trialGrant
	routes []string                // what was asked, in order
	script func(route string) bool // where it answers true, the answer is 503 busy
}

type trialRecorded struct {
	Name, Response string
	Status         int
	Headers        map[string]string
}

// trialGrant is one permission.
type trialGrant struct {
	id, code, secret string
	expires          time.Time
	approved, over   bool
	token, tokenID   string // the upload token that Library made for it
	issue            int
	confirmed        bool
}

func newTrialAccount(r *trialRig) *trialAccount {
	r.t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "cloudcopy", "testdata", "grant-answers.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	var all []trialRecorded
	if err := json.Unmarshal(raw, &all); err != nil {
		r.t.Fatal(err)
	}
	a := &trialAccount{r: r, recorded: map[string]trialRecorded{}}
	for _, one := range all {
		a.recorded[one.Name] = one
	}
	return a
}

// approve is the owner's word for the code that Home shows.
func (a *trialAccount) approve(code string) *trialGrant {
	a.r.t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, g := range a.grants {
		if g.code == code && !g.over {
			g.approved = true
			return g
		}
	}
	a.r.t.Fatalf("nobody gave out the code %q", code)
	return nil
}

// ends is the owner's end of a permission in the account, without Home: the
// service says that it is over, and Library takes its token no more.
func (a *trialAccount) ends(g *trialGrant, atLibraryToo bool) {
	a.r.t.Helper()
	a.mu.Lock()
	g.over = true
	a.mu.Unlock()
	if atLibraryToo {
		a.takesBack(g)
	}
}

// takesBack has Library's own command take a token away.
func (a *trialAccount) takesBack(g *trialGrant) {
	a.mu.Lock()
	id := g.tokenID
	a.mu.Unlock()
	if id == "" {
		return
	}
	if _, err := a.r.library.command("token", "revoke", "--grant", g.id); err != nil {
		a.r.finds("Library's command does not take a token away: %v", err)
	}
}

// asked is how often a route was asked so far.
func (a *trialAccount) asked(route string) (n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, one := range a.routes {
		if one == route {
			n++
		}
	}
	return n
}

// secrets is what must be in no answer, line or error.
func (a *trialAccount) secrets() (all []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, g := range a.grants {
		all = append(all, g.id, g.secret)
		if g.token != "" {
			all = append(all, g.token)
		}
	}
	return all
}

// service answers as the account service does.
func (l *trialLine) service(w http.ResponseWriter, r *http.Request) { l.r.account.serve(w, r) }

func (a *trialAccount) serve(w http.ResponseWriter, r *http.Request) {
	route, ok := strings.CutPrefix(r.URL.Path, "/v1/upload-grants")
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if !ok || err != nil || r.Method != http.MethodPost {
		a.r.finds("Home asked the account service for something else: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
		return
	}
	var ask struct {
		Name, GrantID, DeviceSecret string
		Issue                       int
	}
	if err := json.Unmarshal(body, &ask); err != nil {
		a.answer(w, "a body that is none", nil)
		return
	}
	a.mu.Lock()
	a.routes = append(a.routes, route)
	script := a.script
	var g *trialGrant
	for _, one := range a.grants {
		if one.id == ask.GrantID && one.secret == ask.DeviceSecret {
			g = one
		}
	}
	a.mu.Unlock()
	if script != nil && script(route) {
		a.answer(w, "ask, too many wait", nil)
		return
	}
	switch {
	case route == "":
		g := &trialGrant{id: "ug_" + trialRandom(16), secret: trialRandom(22)[:43], expires: time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)}
		g.code = strings.ToUpper(trialRandom(2) + "-" + trialRandom(2))
		a.mu.Lock()
		a.grants = append(a.grants, g)
		a.mu.Unlock()
		a.answer(w, "ask", map[string]any{"grantId": g.id, "userCode": g.code, "deviceSecret": g.secret, "expiresAt": g.expires.Format(time.RFC3339)})
	case g == nil:
		a.answer(w, "a grant that nobody knows", nil)
	case route == "/redeem":
		a.redeem(w, g)
	case route == "/ack":
		a.mu.Lock()
		over, issue := g.over, g.issue
		if !over && issue > 0 && ask.Issue == issue {
			g.confirmed = true
		}
		a.mu.Unlock()
		switch {
		case over:
			a.answer(w, "ack, over", nil)
		case issue == 0:
			a.answer(w, "ack, no token yet", nil)
		case ask.Issue != issue:
			a.answer(w, "ack, an older issue", nil)
		default:
			a.answer(w, "ack", nil)
		}
	case route == "/revoke":
		a.mu.Lock()
		first := !g.over
		g.over = true
		a.mu.Unlock()
		if first {
			a.takesBack(g)
		}
		a.answer(w, "revoke", nil)
	default:
		a.r.finds("Home asked the account service for %s", r.URL.Path)
		http.NotFound(w, r)
	}
}

// redeem gives out the token that Library's own command makes for the grant.
func (a *trialAccount) redeem(w http.ResponseWriter, g *trialGrant) {
	a.mu.Lock()
	approved, over, confirmed := g.approved, g.over, g.confirmed
	a.mu.Unlock()
	switch {
	case over || confirmed:
		a.answer(w, "redeem, active", nil)
		return
	case !approved:
		a.answer(w, "redeem, nobody has decided", nil)
		return
	}
	printed, err := a.r.library.command("pair", "--upload-only", "--grant", g.id, "--name", "Home")
	var made struct{ ID, Token string }
	if err == nil {
		err = json.Unmarshal([]byte(printed), &made)
	}
	if err != nil || made.Token == "" {
		a.r.finds("Library's command makes no upload token: %v", err)
		a.answer(w, "redeem, the host has failed", nil)
		return
	}
	a.mu.Lock()
	g.token, g.tokenID, g.issue = made.Token, made.ID, g.issue+1
	issue := g.issue
	a.mu.Unlock()
	a.answer(w, "redeem, approved", map[string]any{"libraryURL": "https://" + trialLibrary, "libraryName": "Library", "uploadToken": made.Token, "issue": issue})
}

// answer gives the recorded answer of that name, with what this run has in place
// of the record's own ids, times and tokens.
func (a *trialAccount) answer(w http.ResponseWriter, name string, with map[string]any) {
	rec, ok := a.recorded[name]
	if !ok {
		a.r.finds("no answer %q is recorded", name)
		panic(http.ErrAbortHandler)
	}
	body := rec.Response
	if with != nil {
		var was map[string]any
		if err := json.Unmarshal([]byte(body), &was); err != nil {
			a.r.finds("the recorded answer %q: %v", name, err)
		}
		for k, v := range with {
			if _, there := was[k]; !there {
				a.r.finds("the recorded answer %q has no %s", name, k)
			}
			was[k] = v
		}
		raw, err := json.Marshal(was)
		if err != nil {
			a.r.finds("the answer %q: %v", name, err)
		}
		body = string(raw) + "\n"
	}
	for k, v := range rec.Headers {
		w.Header().Set(k, v)
	}
	w.WriteHeader(rec.Status)
	_, _ = io.WriteString(w, body)
}

// trialRandom is n random bytes in hexadecimal.
func trialRandom(n int) string {
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}
