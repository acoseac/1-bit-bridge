package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
	"github.com/acoseac/1-bit-bridge/internal/fsutil"
)

// directMediaCheckName is the direct-media line's name in both doctors.
const directMediaCheckName = "direct-media"

// directMediaDoctorTrust is bridge doctor's trust check's seam: zero, the
// process's own, in production; a test sets it and puts it back.
var directMediaDoctorTrust directmedia.Trust

// doctorDirectMedia is bridge doctor's doctor.Deps.DirectMedia for cfg
// (backlog B1004 PR 3a): nothing where directMedia.enabled, mirror.enabled
// and directMedia.hostedTenant are all off; else one line from a reading of the state
// directory taken now, by a reader that says nothing in the log, as the
// process the doctor runs in sees it, which the line says it is. Where
// direct media is on, the reading asks whether the bridge's own serve
// answers on the metrics socket (metricsSocketFound), so the line never
// shows healthy what the classifier refuses. While the resolver is on, the
// signer's line follows it (directMediaSignerCheck), asked only where this
// process runs as the running bridge serve's user (signerNotAskedHere).
func doctorDirectMedia(cfg *config.Config) func(context.Context) []doctor.Check {
	return func(ctx context.Context) []doctor.Check {
		if !cfg.DirectMedia.Enabled && !cfg.Mirror.Enabled && !cfg.DirectMedia.HostedTenant {
			return nil
		}
		rc := directmedia.Config{
			StateDir: cfg.DirectMedia.StateDir, DirectMedia: cfg.DirectMedia.Enabled,
			Owners: cfg.DirectMediaOwners(), CannotRun: cfg.DirectMediaCannotRun(),
			Trust: directMediaDoctorTrust, Quiet: true,
		}
		var note, hint string
		if cfg.DirectMedia.Enabled && !slices.Contains(rc.CannotRun, metricsSocketSetting) {
			rc.MetricsServing = func() (serves bool) {
				serves, note, hint = metricsSocketFound(cfg.DirectMedia.MetricsSocket, cfg.DataDir, net.DialTimeout)
				return serves
			}
		}
		s := directmedia.New(rc).Poll()
		uid := os.Geteuid()
		if directMediaDoctorTrust.BridgeUID != nil {
			uid = *directMediaDoctorTrust.BridgeUID
		}
		c := freshDirectMediaCheck(cfg, s, uid == 0, time.Now())
		if note != "" {
			c.Summary += "; " + note
			if c.Status == doctor.OK {
				c.Status, c.Hint = doctor.Warn, hint
			}
		}
		signer := &directmedia.Signer{Socket: cfg.DirectMedia.SignerSocket}
		if cfg.DirectMedia.SignerUID != nil {
			signer.UID = *cfg.DirectMedia.SignerUID
		}
		return append([]doctor.Check{c}, directMediaSignerCheck(ctx, cfg, signerNotAskedHere(cfg), signer.Health)...)
	}
}

// freshDirectMediaCheck is directMediaCheck's line for s, bridge doctor's own
// reading, taken at now. Where that says that new requests ask for no
// library hold, this adds that it goes by the files as they are now: a fresh
// reader has no version to compare a policy with, so it can take one that a
// running serve did not, an earlier one's cutoff still in force there.
func freshDirectMediaCheck(cfg *config.Config, s *directmedia.Snapshot, root bool, now time.Time) doctor.Check {
	c := directMediaCheck(cfg, s, root, "a reading taken now: ", now)
	if s.HoldNotAsked(holdByCutoffAlone(cfg)) {
		c.Summary += "; this goes by the files as they are now: what a running serve goes by is on the console's Diagnostics page"
	}
	return c
}

// directMediaSignerCheckName is the doctors' line for the signer (backlog
// B1004 PR 3c).
const directMediaSignerCheckName = "direct-media-signer"

// directMediaSignerCheck is the signer's line for cfg, nil unless the
// resolver is on: while a direct-media setting cannot run, a fail naming
// each by its path, the signer asked nothing; where notAsked says why this
// process may not ask it, a warn saying so; else whether the signer's GET
// /v1/health answers, asked through health, its failure named by its closed
// outcome alone.
func directMediaSignerCheck(ctx context.Context, cfg *config.Config, notAsked string, health func(context.Context) error) []doctor.Check {
	if cfg.DirectMediaResolver() != "on" {
		return nil
	}
	c := doctor.Check{Name: directMediaSignerCheckName, Status: doctor.Fail,
		Hint: "the control plane runs the tenant's signer on directMedia.signerSocket as directMedia.signerUID: check that it runs, and both settings"}
	var failed *directmedia.Error
	if cannot := cfg.DirectMediaCannotRun(); len(cannot) > 0 {
		c.Summary = "the signer is not asked while a setting cannot run: " + strings.Join(cannot, ", ")
		c.Hint = "set each through its BRIDGE_ variable, as the control plane does"
	} else if notAsked != "" {
		c.Status, c.Summary, c.Hint = doctor.Warn, "the signer is not asked: "+notAsked, "run bridge doctor as the running bridge serve's own user"
	} else if err := health(ctx); err == nil {
		c.Status, c.Summary, c.Hint = doctor.OK, "the signer answers its health check", ""
	} else if errors.As(err, &failed) {
		c.Summary = "the signer does not answer its health check (" + string(failed.Failure) + ")"
	} else {
		c.Summary = "the signer's health check did not end before the doctor's run"
	}
	return []doctor.Check{c}
}

// signerNotAskedHere is why bridge doctor, as its process runs, may not ask
// the signer's health, "" where it may: the signer takes the bridge's UID
// alone and closes any other's connection unread, so a run as another user
// than the running bridge serve's would report a healthy signer as down.
// Off Linux the transport answers before it dials.
func signerNotAskedHere(cfg *config.Config) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	serving, ok := readServingBridge("/proc", filepath.Join(cfg.DataDir, serverPIDFileName))
	switch {
	case !ok:
		return "no running bridge serve of this data dir shows whose user the signer takes"
	case serving.euid != os.Geteuid():
		return "this process runs as another user than the bridge serve, whose user alone the signer takes"
	}
	return ""
}

// servingDirectMediaChecks is the console doctor's direct-media lines: the
// state's (servingDirectMediaCheck), and the signer's, asked through serve's
// own resolver, as the serving process runs, by boot's settings; nil
// resolver where serve made none.
func servingDirectMediaChecks(boot *config.Config, snapshot func() *directmedia.Snapshot, now func() time.Time, resolver *directmedia.Resolver) servingDirectMedia {
	state := servingDirectMediaCheck(boot, snapshot, now)
	return func(current *config.Config) func(context.Context) []doctor.Check {
		lines := state(current)
		return func(ctx context.Context) []doctor.Check {
			return append(lines(ctx), directMediaSignerCheck(ctx, boot, "", resolver.Health)...)
		}
	}
}

// metricsReadCap is the most bridge doctor reads of the metrics socket's
// answer, its head and its body each, and of a data dir's record of its
// serve's instance: 8 KiB, over three times the largest body the bridge's
// own answer was measured at (below), a margin and no proven bound on what a
// serve answers.
const metricsReadCap = 8 << 10

// asRootAndAsTheBridge is the hint where a run cannot tie the socket: a run
// as root verifies the socket, and one as the bridge's user the state.
const asRootAndAsTheBridge = "run bridge doctor as root to verify the metrics socket is this bridge's, and as the bridge's own user to verify the state's trust"

// metricsSocketFound is bridge doctor's reading of the metrics socket at
// path, dialled through dial (net.DialTimeout in production): it serves
// where the document it answers, a 200, carries the instance dataDir's serve
// recorded (directMediaInstanceFile), read from a regular file of at most
// metricsReadCap bytes, opened without following a link or waiting on a
// pipe; and not where nothing listens; where that cannot be told (this user
// may not reach the path, or the dial lacked a resource of this process or
// its host, as dialDenied and dialLacked read their platform's errors), or
// the document is another bridge's, it is taken to serve, note saying why,
// in the words of what the dial did, and hint what to do. It reads one
// response, every byte its connection's reads return counted: the head (the
// status line, the headers and their blank line) within metricsReadCap
// bytes; then the body on the wire, a chunked body's size lines, extensions
// and CRLFs counted with its data, within metricsReadCap + 1 bytes more,
// those the reader took with the head among them, so the connection returns
// at most 2 × metricsReadCap + 1 bytes; and the decoded body within
// metricsReadCap bytes, its end inside them. Past any of them the listener
// is unverified and the connection is closed undrained: a document whose
// framing alone takes its body past the budget is read no further. The
// bridge's own answer, measured, was a head of 134 bytes and an 839-byte
// body sent with its length in an ordinary state, and a head of 141 bytes
// and a 2,255-byte body sent chunked, 2,267 bytes on the wire, for a
// synthetic held-state document built for the measurement: observations of
// those two documents, which bound nothing a serve may answer.
func metricsSocketFound(path, dataDir string, dial func(network, address string, timeout time.Duration) (net.Conn, error)) (serves bool, note, hint string) {
	c, err := dial("unix", path, time.Second)
	switch lacked := dialLacked(err); {
	case dialDenied(err):
		return true, "whether the metrics socket serves is not verified: this user may not reach its path", asRootAndAsTheBridge
	case lacked != "":
		return true, "this process or its host had no " + lacked + " to spare for a connection to the metrics socket, so whether it serves is not verified",
			"run bridge doctor again once this process and its host have " + lacked + " to spare"
	case err != nil:
		return false, "", ""
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	req, _ := http.NewRequest(http.MethodGet, "http://metrics/v1/metrics", nil)
	head := &io.LimitedReader{R: c, N: metricsReadCap}
	br := bufio.NewReader(head)
	var doc struct{ Instance string }
	var resp *http.Response
	var body []byte
	if err = req.Write(c); err == nil {
		resp, err = http.ReadResponse(br, req)
	}
	if err == nil && resp.StatusCode != http.StatusOK {
		err = errors.New(resp.Status)
	}
	if err == nil {
		// The body's wire budget, less what br took past the head: br's
		// buffer is smaller than the head's cap, so the limit stays above 0.
		head.N = metricsReadCap + 1 - int64(br.Buffered())
		body, err = readWithinCap(resp.Body)
	}
	if err == nil {
		err = json.Unmarshal(body, &doc)
	}
	f, rerr := fsutil.OpenLockFileNoFollow(dataDir, directMediaInstanceFile, "", 0, false)
	var recorded []byte
	if rerr == nil {
		recorded, rerr = readWithinCap(f)
		_ = f.Close()
	}
	const unverified = "the metrics socket answers, but that it is this bridge's is not verified: "
	switch {
	case err != nil:
		return true, unverified + "it answered this user no document", asRootAndAsTheBridge
	case errors.Is(rerr, fs.ErrNotExist):
		return true, unverified + "no running bridge serve has recorded itself here", "start bridge serve, which records itself in its data dir"
	case errors.Is(rerr, fs.ErrPermission):
		return true, unverified + "this user may not read what its serve recorded", asRootAndAsTheBridge
	case rerr != nil:
		return true, unverified + "its data dir's record is not a file a serve writes", "restart bridge serve, which writes the record anew"
	case doc.Instance == "" || doc.Instance != strings.TrimSpace(string(recorded)):
		return true, "the metrics socket answers, but its listener is not this data dir's bridge",
			"give each data dir's bridge a directMedia.metricsSocket of its own and restart bridge serve"
	}
	return true, "", ""
}

// readWithinCap reads r to its end, which must come within metricsReadCap
// bytes: it reads one byte past them at most.
func readWithinCap(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, metricsReadCap+1))
	if err == nil && len(b) > metricsReadCap {
		err = errors.New("past its cap")
	}
	return b, err
}

// servingDirectMedia is the console doctor's direct-media line, for the
// config its run loaded (nil where none loaded).
type servingDirectMedia func(current *config.Config) func(context.Context) []doctor.Check

// servingDirectMediaCheck is the console doctor's direct-media line in the
// serving process: the snapshot serve's own reader last published (snapshot,
// readerSnapshot's), judged at now() when the console asks, so a snapshot a
// stopped watcher left reads unhealthy once what it says is no longer
// current: an active hold past ConfirmBound, the policy past its validUntil,
// which is the only bound where no hold is asked. Beside it stand the
// settings serve started with (boot), whatever the file says now, which
// serve reads at its next start alone. snapshot is nil where serve started no reader (the three
// switches off at its start), a branch of its own: no line, or, where the
// settings read now turn a switch on, a warn that this takes effect at
// the next start. With a reader, settings read now that differ from boot's
// add that they take effect at the next start.
func servingDirectMediaCheck(boot *config.Config, snapshot func() *directmedia.Snapshot, now func() time.Time) servingDirectMedia {
	return func(current *config.Config) func(context.Context) []doctor.Check {
		return func(context.Context) []doctor.Check {
			if snapshot == nil {
				if current == nil || (!current.DirectMedia.Enabled && !current.Mirror.Enabled && !current.DirectMedia.HostedTenant) {
					return nil
				}
				return []doctor.Check{{
					Name: directMediaCheckName, Status: doctor.Warn,
					Summary: "serve started with direct media, the mirror and the hosted-tenant hold off and reads no direct-media state; the settings read now turn one on, which takes effect at the next start",
					Hint:    "restart bridge serve to read the direct-media state",
				}}
			}
			c := directMediaCheck(boot, snapshot(), os.Geteuid() == 0, "serve's reading: ", now())
			if current != nil && !sameDirectMediaSettings(boot, current) {
				c.Summary += "; the direct-media settings read now differ from serve's and take effect at the next start"
			}
			return []doctor.Check{c}
		}
	}
}

// readerSnapshot is r's Snapshot, the console's source of serve's state, or
// nil where serve started no reader.
func readerSnapshot(r *directmedia.Reader) func() *directmedia.Snapshot {
	if r == nil {
		return nil
	}
	return r.Snapshot
}

// sameDirectMediaSettings reports whether a and b hold the same direct-media
// and mirror settings.
func sameDirectMediaSettings(a, b *config.Config) bool {
	x, y := a.DirectMedia, b.DirectMedia
	uid := func(p *int) int {
		if p == nil {
			return -1
		}
		return *p
	}
	if uid(x.SignerUID) != uid(y.SignerUID) || (x.SignerUID == nil) != (y.SignerUID == nil) {
		return false
	}
	x.SignerUID, y.SignerUID = nil, nil
	return x == y && a.Mirror == b.Mirror &&
		strings.Join(a.DirectMediaCannotRun(), ",") == strings.Join(b.DirectMediaCannotRun(), ",")
}

// directMediaCheck is the line for cfg and a reading s, by a process that
// runs as root where root is set, its summary opening with reading (whose
// reading it is), judged at now rather than as s was published: the policy
// taken by Snapshot.PolicyCurrentAt, stale past its validUntil and unvouched
// beside a setting that cannot run, and an active library hold by
// Hold.AdmitsAt at its epoch. It states the state alone: a fail for a setting
// that cannot run, an untrusted state (a root run's, and one whose trust
// could not be established, in their own words), a marker in a state this
// bridge does not know, no policy, a stale or unvouched one beside a migrated
// marker, a newest policy not taken beside one in force that is stale or
// unvouched, a policy in a state this bridge does not know, a library hold
// that cannot be read (but one missing that no new request asks,
// Snapshot.HoldNotAsked, which is said and is no failure), read active and
// now unconfirmed, held for a lapse alone under the hosted-tenant hold and
// now unconfirmed, or in a state this bridge does not know; a warn for a
// marker not taken, a newest policy not taken beside one in force and
// current, and a library held (a hosted lapse said confirmed) or being
// deleted; ok otherwise. It names settings and states, never a path or a
// value.
func directMediaCheck(cfg *config.Config, s *directmedia.Snapshot, root bool, reading string, now time.Time) doctor.Check {
	c := doctor.Check{Name: directMediaCheckName, Status: doctor.OK}
	var said []string
	fail := func(summary, hint string) {
		if c.Status != doctor.Fail {
			c.Hint = hint
		}
		c.Status = doctor.Fail
		said = append(said, summary)
	}
	warn := func(summary, hint string) {
		if c.Status == doctor.OK {
			c.Status, c.Hint = doctor.Warn, hint
		}
		said = append(said, summary)
	}
	on := []string{}
	if cfg.DirectMedia.Enabled {
		on = append(on, "direct media on (resolver "+cfg.DirectMediaResolver()+")")
	}
	if cfg.Mirror.Enabled {
		on = append(on, "the mirror on")
	}
	if cfg.DirectMedia.HostedTenant {
		on = append(on, "the hosted-tenant hold on")
	}
	said = append(said, reading+strings.Join(on, ", "))
	// The metrics socket named among what cannot run where the settings
	// can run it is a socket that does not serve: said apart.
	cannot, socket := s.CannotRun, false
	if slices.Contains(cannot, metricsSocketSetting) && !slices.Contains(cfg.DirectMediaCannotRun(), metricsSocketSetting) {
		cannot = slices.DeleteFunc(slices.Clone(cannot), func(p string) bool { return p == metricsSocketSetting })
		socket = true
	}
	if len(cannot) > 0 {
		fail("cannot run: "+strings.Join(cannot, ", "),
			"set each through its BRIDGE_ variable, as the control plane does: a value that does not parse, white space alone included, fails closed")
	}
	if socket {
		fail("the metrics socket does not serve, so no policy is current",
			"serve makes the metrics socket as it starts, and leaves a path that holds anything but a socket no process listens on as it is: free directMedia.metricsSocket's path and restart bridge serve")
	}
	if len(s.Owners) == 1 {
		said = append(said, "the state's owner is root alone (signerUID unset or unable to run)")
	}
	m := s.Marker
	switch {
	case m.State == directmedia.StateUntrusted && root:
		// Run as root, bridge doctor verifies the metrics socket alone, and
		// asks it only where direct media is on.
		hint := "run bridge serve, and this check, as the bridge's own user, which verifies the state's trust"
		if cfg.DirectMedia.Enabled {
			hint += ": run as root, bridge doctor verifies the metrics socket alone"
		}
		fail("the state is untrusted: this process runs as root, which can prove nothing out of its own reach", hint)
	case m.State == directmedia.StateUntrusted && m.Reason == directmedia.ReasonUninspectable:
		fail("the state is untrusted: the "+m.Element+"'s trust could not be established, since it could not be inspected",
			"the bridge opens each of the state's files as a path and reads its owner, which failed here: check the filesystem the state directory is on")
	case m.State == directmedia.StateUntrusted && m.Reason == directmedia.ReasonStateDir:
		fail("the state is untrusted: directMedia.stateDir names no directory the bridge can reach ("+m.Element+")",
			"the control plane makes the state directory when it provisions the tenant: check directMedia.stateDir")
	case m.State == directmedia.StateUntrusted:
		fail(fmt.Sprintf("the state is untrusted: %s at the %s", m.Reason, m.Element),
			"the state directory, every directory above it and its files must be owned by root or signerUID, refuse the bridge's user's writes, and be reached through no link")
	case m.State == directmedia.MigrationLocal && m.Reason == directmedia.ReasonMissing:
		said = append(said, "no marker in the state directory: the library reads as local")
	case m.State == directmedia.MigrationDirectEnabled && m.Reason != "":
		warn(fmt.Sprintf("the marker is not taken (%s) and reads as direct_enabled", m.Reason),
			"the control plane writes a marker the bridge can take")
	case m.State == directmedia.MigrationLocal, m.State == directmedia.MigrationCopying,
		m.State == directmedia.MigrationVerified, m.State == directmedia.MigrationDirectEnabled:
		said = append(said, "the marker reads "+string(m.State))
	default:
		fail("the marker reads a state this bridge does not know", "update the bridge, or have the control plane write a marker this version takes")
	}
	if cfg.DirectMedia.Enabled && m.Migrated() {
		p := s.Policy
		const rewrite = "the control plane writes the policy before the marker reads direct_enabled, and again at least every minute"
		const vouch = "set each setting named as unable to run through its BRIDGE_ variable"
		switch {
		case p.State == directmedia.PolicyNone, p.State == directmedia.PolicyInvalid && p.Taken == nil:
			fail("no policy taken"+reasonOf(p.Reason), rewrite)
		case p.Taken == nil || !slices.Contains([]directmedia.PolicyState{directmedia.PolicyCurrent,
			directmedia.PolicyStale, directmedia.PolicyUnvouched, directmedia.PolicyInvalid}, p.State):
			fail("the policy reads a state this bridge does not know", rewrite)
		case p.State == directmedia.PolicyInvalid:
			// A newer file refused: the one taken stays in force, judged now.
			v := p.Taken.Version
			switch policyAt(s, now) {
			case directmedia.PolicyCurrent:
				warn(fmt.Sprintf("the newest policy is not taken (%s); version %d stays in force", p.Reason, v),
					"the control plane writes a policy the bridge can take, at a version above the one taken")
			case directmedia.PolicyStale:
				fail(fmt.Sprintf("the newest policy is not taken (%s), and version %d, the one in force, is stale", p.Reason, v), rewrite)
			default:
				fail(fmt.Sprintf("the newest policy is not taken (%s), and version %d, the one in force, is not current beside a setting that cannot run", p.Reason, v), vouch)
			}
		default:
			// The policy taken, as it is now rather than as it was published.
			v := p.Taken.Version
			switch policyAt(s, now) {
			case directmedia.PolicyCurrent:
				said = append(said, fmt.Sprintf("policy version %d current", v))
			case directmedia.PolicyStale:
				fail(fmt.Sprintf("policy version %d is stale", v), rewrite)
			default:
				fail(fmt.Sprintf("policy version %d is not current beside a setting that cannot run", v), vouch)
			}
		}
		if p.Taken != nil && directmedia.UnusableCutoff(p.Taken, now) {
			fail(fmt.Sprintf("policy version %d's legacy cutoff is in force with a minClientVersion that does not parse as a version, so no app can be judged against it", p.Taken.Version),
				"the control plane writes minClientVersion as the app's version, 2.4 or 2.4.1")
		}
	}
	switch h := s.Hold; h.State {
	case directmedia.HoldActive:
		if !h.AdmitsAt(h.Epoch, now) {
			fail(fmt.Sprintf("the library hold read active at epoch %d is unconfirmed: %s", h.Epoch, unconfirmed(h, now)),
				"the library hold is confirmed at each of serve's polls, every two seconds: one unconfirmed for longer means the polls stopped or the clock moved; restart bridge serve")
			break
		}
		said = append(said, fmt.Sprintf("the library hold active at epoch %d", h.Epoch))
	case directmedia.HoldHeld:
		held, lapse := "the library is held ("+strings.Join(h.Reasons, ", ")+")", cfg.DirectMedia.HostedTenant && h.LapsedAlone()
		switch {
		case lapse && !h.ExportAdmitsAt(now):
			// A hosted lapse's downloads go on only while it is confirmed.
			fail(held+" and unconfirmed: "+unconfirmed(h, now),
				"the library hold is confirmed at each of serve's polls, every two seconds: one unconfirmed for longer means the polls stopped or the file went stale; restart bridge serve")
		case lapse:
			warn(held+", the hold confirmed", "the control plane releases the library hold")
		default:
			warn(held, "the control plane releases the library hold")
		}
	case directmedia.HoldDeleting:
		warn("the library is being deleted", "the control plane deletes the library")
	case directmedia.HoldUnknown:
		if s.HoldNotAsked(holdByCutoffAlone(cfg)) {
			said = append(said, "no library hold; with these settings new requests ask for none")
			break
		}
		fail("the library hold cannot be read"+reasonOf(h.Reason),
			"the control plane writes libraryhold.json into the state directory, and again at least every minute")
	default:
		fail("the library hold reads a state this bridge does not know",
			"update the bridge, or have the control plane write a library hold this version takes")
	}
	c.Summary = strings.Join(said, "; ")
	return c
}

// policyAt is what s's policy taken is at now: current where
// Snapshot.PolicyCurrentAt says so, stale past its validUntil, and otherwise
// unvouched, in time beside a setting that cannot run. s's policy is taken.
func policyAt(s *directmedia.Snapshot, now time.Time) directmedia.PolicyState {
	switch {
	case s.PolicyCurrentAt(now):
		return directmedia.PolicyCurrent
	case !s.Policy.Taken.CurrentAt(now):
		return directmedia.PolicyStale
	}
	return directmedia.PolicyUnvouched
}

// unconfirmed is why an active hold h admits no write at now, which
// Hold.AdmitsAt decided: the clock behind its last confirmation, its file's
// validUntil passed, or no poll within ConfirmBound.
func unconfirmed(h directmedia.Hold, now time.Time) string {
	switch {
	case h.CheckedAt.IsZero():
		return "no poll has confirmed it"
	case now.Before(h.CheckedAt):
		return "the clock is behind its last confirmation"
	case !now.Before(h.ValidUntil):
		return "its file's validUntil has passed"
	}
	return fmt.Sprintf("no poll has confirmed it within %s", directmedia.ConfirmBound)
}

// reasonOf is " (reason)", or nothing for none.
func reasonOf(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + reason + ")"
}
