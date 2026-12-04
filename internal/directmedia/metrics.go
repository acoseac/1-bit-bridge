package directmedia

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/fsutil"
	"github.com/acoseac/1-bit-bridge/internal/handshakelog"
)

// The metrics socket (the plan's §6): HTTP/1.1 on a Unix stream socket at
// directMedia.metricsSocket, one route, GET /v1/metrics, a JSON document of
// the counts by class since the process started under a boot ID, beside the
// state the bridge applies. Only a peer of the allowed UID, root in
// production, is served; every other connection is closed unread. A socket
// left at the path by a process that no longer listens is removed; anything
// else there, a live socket included, is left as it is, and the endpoint
// stays closed, which refuses the eligible class (Config.MetricsServing).
// A starter holds <socket>.lock from before it records its instance and
// proves a socket stale until its server closes, so two starters never
// remove each other's socket.

// MetricsConfig is the metrics socket's.
type MetricsConfig struct {
	// Socket is directMedia.metricsSocket.
	Socket string
	// Peer is the one UID served: zero, root's, in production; a test sets
	// its own.
	Peer int
	// Facts is the Reader serve runs.
	Facts Facts
	// Learned is the facts learned from the signer; nil for none.
	Learned *Learned
	// Counters is the counts the byte routes keep.
	Counters *Counters
	// Resolver is config.DirectMediaResolver(): on, off or invalid.
	Resolver string
	// Instance is the start's instance serve records in its data dir, for
	// bridge doctor to tie the socket to that data dir's serve.
	Instance string
	// Record, where set, records Instance once Listen holds the lock beside
	// the path and before it judges the path; its error, an errno said and
	// never its words, leaves the socket unmade.
	Record func() error
	// Now is the clock; nil for time.Now.
	Now func() time.Time
}

// MetricsServer is the metrics socket. Listen makes it, Serve serves it on
// a goroutine of its own, Close ends both and removes the socket it made.
type MetricsServer struct {
	cfg     MetricsConfig
	srv     *http.Server
	ln      *net.UnixListener
	bound   os.FileInfo // the socket Listen made, as its path named it
	lock    *os.File    // the lock beside the socket, held while it serves
	serving atomic.Bool
	served  chan struct{}
	said    sync.Map // a peer UID whose refusal was said
}

// NewMetricsServer is the socket for cfg, not yet made.
func NewMetricsServer(cfg MetricsConfig) *MetricsServer {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	m := &MetricsServer{cfg: cfg, served: make(chan struct{})}
	m.srv = &http.Server{
		Handler:           http.HandlerFunc(m.metrics),
		ErrorLog:          handshakelog.ErrorLog(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	return m
}

// Listen makes the socket at cfg.Socket, mode 0600, after recording the
// start's instance and removing a socket a process that no longer listens
// left there, and reports whether it serves: false, said once, where the
// host reads no peer's credentials, the instance cannot be recorded, the
// path holds anything else (a live socket, a regular file, a directory) or
// the socket cannot be made.
func (m *MetricsServer) Listen() bool {
	path := m.cfg.Socket
	if path == "" || !peerCheck {
		pkgLog.Warn("direct media: the metrics socket cannot run here; the eligible class is refused",
			"setting", cannotRunMetricsSocket)
		return false
	}
	lock, err := fsutil.OpenLockFile(filepath.Dir(path), filepath.Base(path)+".lock")
	if err == nil {
		if err = fsutil.TryLock(lock); err != nil {
			_ = lock.Close()
		}
	}
	if err != nil {
		pkgLog.Warn("direct media: another starter holds the metrics socket's path, or its lock cannot be taken; the eligible class is refused",
			"setting", cannotRunMetricsSocket, "err", fsErrno(err))
		return false
	}
	m.lock = lock
	defer func() {
		if !m.serving.Load() {
			m.unlock()
		}
	}()
	if r := m.cfg.Record; r != nil {
		if err := r(); err != nil {
			pkgLog.Warn("direct media: this start's instance cannot be recorded, so the metrics socket is not made; the eligible class is refused",
				"setting", cannotRunMetricsSocket, "err", fsErrno(err))
			return false
		}
	}
	if why := clearStaleSocket(path); why != "" {
		pkgLog.Warn("direct media: the metrics socket is not served, and its path is left as it is; the eligible class is refused",
			"setting", cannotRunMetricsSocket, "why", why)
		return false
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		pkgLog.Warn("direct media: the metrics socket cannot be made; the eligible class is refused",
			"setting", cannotRunMetricsSocket, "err", fsErrno(err))
		return false
	}
	ln.SetUnlinkOnClose(false)
	bound, err := os.Lstat(path)
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	if err != nil {
		_ = ln.Close()
		removeIfSame(path, bound)
		pkgLog.Warn("direct media: the metrics socket cannot be made its owner's alone; the eligible class is refused",
			"setting", cannotRunMetricsSocket, "err", fsErrno(err))
		return false
	}
	m.ln, m.bound = ln, bound
	m.serving.Store(true)
	return true
}

// Serve serves the socket Listen made until Close; it returns at once where
// Listen made none.
func (m *MetricsServer) Serve() {
	defer close(m.served)
	if m.ln == nil {
		return
	}
	err := m.srv.Serve(peerListener{UnixListener: m.ln, m: m})
	m.serving.Store(false)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		pkgLog.Warn("direct media: the metrics socket stopped serving; the eligible class is refused",
			"setting", cannotRunMetricsSocket, "err", fsErrno(err))
	}
}

// Serving reports whether the socket serves now: made, its server not
// stopped, and its path naming the socket it made.
func (m *MetricsServer) Serving() bool {
	if !m.serving.Load() {
		return false
	}
	now, err := os.Lstat(m.cfg.Socket)
	return err == nil && os.SameFile(now, m.bound)
}

// Close stops the server, waits for Serve where it ran, within a bound,
// and removes the socket where its path still names the one Listen made.
func (m *MetricsServer) Close() {
	m.serving.Store(false)
	if m.ln == nil {
		return
	}
	_ = m.srv.Close()
	select {
	case <-m.served:
	case <-time.After(5 * time.Second):
		pkgLog.Warn("direct media: the metrics socket's server did not stop within its bound")
	}
	removeIfSame(m.cfg.Socket, m.bound)
	m.unlock()
}

// unlock lets the lock beside the socket go: Linux's flock goes with its
// descriptor.
func (m *MetricsServer) unlock() {
	if m.lock != nil {
		_ = m.lock.Close()
		m.lock = nil
	}
}

// clearStaleSocket leaves path free for the socket, or says why it is not:
// nothing there is free; a socket no process listens on, proved so by a
// connection it refuses, is removed while its path still names it; a socket
// a process listens on, anything that is not a socket, and a path that
// cannot be inspected are left as they are.
func clearStaleSocket(path string) string {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ""
	case err != nil:
		return "its path cannot be inspected"
	case fi.Mode()&fs.ModeSocket == 0:
		return "its path holds something that is not a socket"
	}
	c, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		_ = c.Close()
		return "its path holds a socket another process listens on"
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return "its path holds a socket that cannot be proved stale"
	}
	again, err := os.Lstat(path)
	if err != nil || !os.SameFile(fi, again) {
		return "its path changed while it was proved stale"
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "its stale socket cannot be removed"
	}
	return ""
}

// removeIfSame removes path where it still names was, the socket this
// process made; anything else there is left.
func removeIfSame(path string, was os.FileInfo) {
	if was == nil {
		return
	}
	if now, err := os.Lstat(path); err == nil && os.SameFile(now, was) {
		_ = os.Remove(path)
	}
}

// fsErrno is the errno err holds, never its words, which name the path.
func fsErrno(err error) error {
	if c := causeOf(err); c != nil {
		return c
	}
	return errors.New("not a system error")
}

// peerListener accepts only connections from the allowed UID, closing every
// other unread, and says each other UID once.
type peerListener struct {
	*net.UnixListener
	m *MetricsServer
}

func (l peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		uid, err := PeerUID(c)
		if err == nil && uid == l.m.cfg.Peer {
			return c, nil
		}
		_ = c.Close()
		if _, said := l.m.said.LoadOrStore(uid, true); !said {
			pkgLog.Warn("direct media: the metrics socket closed a connection from a process of another UID, unread",
				"uid", uid, "served", l.m.cfg.Peer)
		}
	}
}

// metrics answers the document at its one path, as the request spells it,
// and 404 to every other path, asked before the method, so another path is
// 404 whatever its method and the route's own 405 to any method but GET: a
// spelling a ServeMux would clean and redirect to the route (`//`, a dot
// segment) included, and an escaped `/` (`/v1%2Fmetrics`), which a
// comparison of the decoded URL.Path would take for the route.
func (m *MetricsServer) metrics(w http.ResponseWriter, r *http.Request) {
	if r.URL.EscapedPath() != "/v1/metrics" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(m.Document())
}

// MetricsDocument is GET /v1/metrics' body (the plan's §6.2, with the
// library hold's refusal and its state, PR 3b): every key present in every
// answer, zeros and nulls included.
type MetricsDocument struct {
	Schema      int               `json:"schema"`
	BootID      string            `json:"bootId"`
	Instance    string            `json:"instance"`
	StartedAt   string            `json:"startedAt"`
	SampledAt   string            `json:"sampledAt"`
	Config      MetricsConfigDoc  `json:"config"`
	Resolver    string            `json:"resolver"`
	Marker      MetricsMarkerDoc  `json:"marker"`
	Policy      MetricsPolicyDoc  `json:"policy"`
	Facts       MetricsFactsDoc   `json:"facts"`
	Bytes       MetricsBytesDoc   `json:"bytes"`
	Refused     MetricsRefusedDoc `json:"refused"`
	LibraryHold MetricsHoldDoc    `json:"libraryHold"`
}

// MetricsConfigDoc is the document's config: valid or invalid, the yaml path
// of each setting that cannot run, and the state's owners.
type MetricsConfigDoc struct {
	State   string   `json:"state"`
	Invalid []string `json:"invalid"`
	Owners  []int    `json:"owners"`
}

// MetricsMarkerDoc is the document's marker.
type MetricsMarkerDoc struct {
	State   string  `json:"state"`
	Reason  *string `json:"reason"`
	Element *string `json:"element"`
}

// MetricsPolicyDoc is the document's policy, its state judged at the
// sample.
type MetricsPolicyDoc struct {
	State               string  `json:"state"`
	Reason              *string `json:"reason"`
	Element             *string `json:"element"`
	Version             *int64  `json:"version"`
	InventoryGeneration *int64  `json:"inventoryGeneration"`
	ValidUntil          *string `json:"validUntil"`
}

// MetricsFactsDoc is the publication facts that stand, and the version a
// standing rollback fact names, null for none.
type MetricsFactsDoc struct {
	Publication int    `json:"publication"`
	Rollback    *int64 `json:"rollback"`
}

// MetricsBytesDoc is the body bytes each class served.
type MetricsBytesDoc struct {
	Eligible           uint64 `json:"eligible"`
	PreCutoff          uint64 `json:"pre_cutoff"`
	PublicationPending uint64 `json:"publication_pending"`
	OperatorRollback   uint64 `json:"operator_rollback"`
	NotMigrated        uint64 `json:"not_migrated"`
	Verified           uint64 `json:"verified"`
	LocalVariant       uint64 `json:"local_variant"`
	NonR2Source        uint64 `json:"non_r2_source"`
	LapsedExport       uint64 `json:"lapsed_export"`
}

// MetricsRefusedDoc is the requests each refusal refused.
type MetricsRefusedDoc struct {
	DirectMediaRequired uint64 `json:"direct_media_required"`
	PolicyUnavailable   uint64 `json:"policy_unavailable"`
	LibraryHeld         uint64 `json:"library_held"`
}

// MetricsHoldDoc is the library hold as the snapshot holds it: its epoch
// and its confirmation null while it is unknown.
type MetricsHoldDoc struct {
	State     string   `json:"state"`
	Reasons   []string `json:"reasons"`
	Epoch     *int64   `json:"epoch"`
	CheckedAt *string  `json:"checkedAt"`
}

// Document is the metrics document now.
func (m *MetricsServer) Document() MetricsDocument {
	now := m.cfg.Now()
	s := m.cfg.Facts.Snapshot()
	c := m.cfg.Counters
	d := MetricsDocument{
		Schema: 1, BootID: c.BootID(), Instance: m.cfg.Instance, StartedAt: timeOf(c.StartedAt()), SampledAt: timeOf(now),
		Config:   MetricsConfigDoc{State: "valid", Invalid: nonNil(s.CannotRun), Owners: append([]int{}, s.Owners...)},
		Resolver: m.cfg.Resolver,
		Marker:   MetricsMarkerDoc{State: string(s.Marker.State), Reason: orNull(s.Marker.Reason), Element: orNull(s.Marker.Element)},
		Policy: MetricsPolicyDoc{State: string(policyStateAt(s, now)), Reason: orNull(s.Policy.Reason),
			Element: orNull(s.Policy.Element)},
		Bytes: MetricsBytesDoc{
			Eligible: c.Bytes(ClassEligible), PreCutoff: c.Bytes(ClassPreCutoff),
			PublicationPending: c.Bytes(ClassPublicationPending), OperatorRollback: c.Bytes(ClassOperatorRollback),
			NotMigrated: c.Bytes(ClassNotMigrated), Verified: c.Bytes(ClassVerified),
			LocalVariant: c.Bytes(ClassLocalVariant), NonR2Source: c.Bytes(ClassNonR2Source),
			LapsedExport: c.Bytes(ClassLapsedExport),
		},
		Refused: MetricsRefusedDoc{
			DirectMediaRequired: c.Refused(RefusalDirectMediaRequired),
			PolicyUnavailable:   c.Refused(RefusalPolicyUnavailable),
			LibraryHeld:         c.Refused(RefusalLibraryHeld),
		},
		LibraryHold: MetricsHoldDoc{State: string(s.Hold.State), Reasons: nonNil(s.Hold.Reasons)},
	}
	if len(s.CannotRun) > 0 {
		d.Config.State = "invalid"
	}
	if p := s.Policy.Taken; p != nil {
		v, g, until := p.Version, p.InventoryGeneration, timeOf(p.ValidUntil)
		d.Policy.Version, d.Policy.InventoryGeneration, d.Policy.ValidUntil = &v, &g, &until
	}
	if l := m.cfg.Learned; l != nil {
		d.Facts.Publication = l.Publications()
		if v, ok := l.Rollback(); ok && (s.Policy.Taken == nil || v > s.Policy.Taken.Version) {
			d.Facts.Rollback = &v
		}
	}
	if h := s.Hold; h.Epoch > 0 {
		e := h.Epoch
		d.LibraryHold.Epoch = &e
	}
	if !s.Hold.CheckedAt.IsZero() {
		at := timeOf(s.Hold.CheckedAt)
		d.LibraryHold.CheckedAt = &at
	}
	return d
}

// policyStateAt is s's policy state judged at now, as the classifier judges
// it: a policy taken is current, stale or unvouched now, whatever the poll
// said; none and invalid stay as published.
func policyStateAt(s *Snapshot, now time.Time) PolicyState {
	p := s.Policy
	switch {
	case p.Taken == nil, p.State == PolicyInvalid, p.State == PolicyNone:
		return p.State
	case s.PolicyCurrentAt(now):
		return PolicyCurrent
	case !p.Taken.CurrentAt(now):
		return PolicyStale
	}
	return PolicyUnvouched
}

func timeOf(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return append([]string(nil), s...)
}
