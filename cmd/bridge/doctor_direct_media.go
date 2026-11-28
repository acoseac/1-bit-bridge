package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/directmedia"
	"github.com/acoseac/1-bit-bridge/internal/doctor"
)

// directMediaCheckName is the direct-media line's name in both doctors.
const directMediaCheckName = "direct-media"

// directMediaDoctorTrust is bridge doctor's trust check's seam: zero, the
// process's own, in production; a test sets it and puts it back.
var directMediaDoctorTrust directmedia.Trust

// doctorDirectMedia is bridge doctor's doctor.Deps.DirectMedia for cfg
// (backlog B1004 PR 3a): nothing where directMedia.enabled and
// mirror.enabled are both off; else one line from a reading of the state
// directory taken now, by a reader that says nothing in the log, as the
// process the doctor runs in sees it, which the line says it is.
func doctorDirectMedia(cfg *config.Config) func(context.Context) []doctor.Check {
	return func(context.Context) []doctor.Check {
		if !cfg.DirectMedia.Enabled && !cfg.Mirror.Enabled {
			return nil
		}
		s := directmedia.New(directmedia.Config{
			StateDir: cfg.DirectMedia.StateDir, DirectMedia: cfg.DirectMedia.Enabled,
			Owners: cfg.DirectMediaOwners(), CannotRun: cfg.DirectMediaCannotRun(),
			Trust: directMediaDoctorTrust, Quiet: true,
		}).Poll()
		uid := os.Geteuid()
		if directMediaDoctorTrust.BridgeUID != nil {
			uid = *directMediaDoctorTrust.BridgeUID
		}
		return []doctor.Check{directMediaCheck(cfg, s, uid == 0, "a reading taken now: ")}
	}
}

// servingDirectMedia is the console doctor's direct-media line, for the
// config its run loaded (nil where none loaded).
type servingDirectMedia func(current *config.Config) func(context.Context) []doctor.Check

// servingDirectMediaCheck is the console doctor's direct-media line in the
// serving process: the state serve's own reader last published, beside the
// settings serve started with (boot), whatever the file says now, which serve
// reads at its next start alone. r is nil where serve started no reader (both
// switches off at its start), a branch of its own: no line, or, where the
// settings read now turn either switch on, a warn that this takes effect at
// the next start. With a reader, settings read now that differ from boot's
// add that they take effect at the next start.
func servingDirectMediaCheck(boot *config.Config, r *directmedia.Reader) servingDirectMedia {
	return func(current *config.Config) func(context.Context) []doctor.Check {
		return func(context.Context) []doctor.Check {
			if r == nil {
				if current == nil || (!current.DirectMedia.Enabled && !current.Mirror.Enabled) {
					return nil
				}
				return []doctor.Check{{
					Name: directMediaCheckName, Status: doctor.Warn,
					Summary: "serve started with direct media and the mirror off and reads no direct-media state; the settings read now turn one on, which takes effect at the next start",
					Hint:    "restart bridge serve to read the direct-media state",
				}}
			}
			c := directMediaCheck(boot, r.Snapshot(), os.Geteuid() == 0, "serve's reading: ")
			if current != nil && !sameDirectMediaSettings(boot, current) {
				c.Summary += "; the direct-media settings read now differ from serve's and take effect at the next start"
			}
			return []doctor.Check{c}
		}
	}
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
// reading it is). It states the state alone: a fail for a setting that
// cannot run, an untrusted state (a root run's in its own words), a marker
// in a state this bridge does not know, no policy, a stale or unvouched one
// beside a migrated marker, a policy in a state this bridge does not know,
// and a library hold that cannot be read or in a state this bridge does not
// know; a warn for a marker not taken, a newest policy not taken beside one
// that stays in force, and a library held or being deleted; ok otherwise. It
// names settings and states, never a path or a value.
func directMediaCheck(cfg *config.Config, s *directmedia.Snapshot, root bool, reading string) doctor.Check {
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
	said = append(said, reading+strings.Join(on, ", "))
	if len(s.CannotRun) > 0 {
		fail("cannot run: "+strings.Join(s.CannotRun, ", "),
			"set each through its BRIDGE_ variable, as the control plane does: a value that does not parse, white space alone included, fails closed")
	}
	if len(s.Owners) == 1 {
		said = append(said, "the state's owner is root alone (signerUID unset or unable to run)")
	}
	m := s.Marker
	switch {
	case m.State == directmedia.StateUntrusted && root:
		fail("the state is untrusted: this process runs as root, which can prove nothing out of its own reach",
			"run bridge serve, and this check, as the bridge's own user")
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
		version := int64(0)
		if p.Taken != nil {
			version = p.Taken.Version
		}
		const rewrite = "the control plane writes the policy before the marker reads direct_enabled, and again at least every minute"
		switch {
		case p.State == directmedia.PolicyCurrent && p.Taken != nil:
			said = append(said, fmt.Sprintf("policy version %d current", version))
		case p.State == directmedia.PolicyStale && p.Taken != nil:
			fail(fmt.Sprintf("policy version %d is stale", version), rewrite)
		case p.State == directmedia.PolicyUnvouched && p.Taken != nil:
			fail(fmt.Sprintf("policy version %d is not current beside a setting that cannot run", version),
				"set each setting named as unable to run through its BRIDGE_ variable")
		case p.State == directmedia.PolicyInvalid && p.Taken != nil:
			warn(fmt.Sprintf("the newest policy is not taken (%s); version %d stays in force", p.Reason, version),
				"the control plane writes a policy the bridge can take, at a version above the one taken")
		case p.State == directmedia.PolicyNone, p.State == directmedia.PolicyInvalid:
			fail("no policy taken"+reasonOf(p.Reason), rewrite)
		default:
			fail("the policy reads a state this bridge does not know", rewrite)
		}
	}
	switch h := s.Hold; h.State {
	case directmedia.HoldActive:
		said = append(said, fmt.Sprintf("the library hold active at epoch %d", h.Epoch))
	case directmedia.HoldHeld:
		warn("the library is held ("+strings.Join(h.Reasons, ", ")+")", "the control plane releases the library hold")
	case directmedia.HoldDeleting:
		warn("the library is being deleted", "the control plane deletes the library")
	case directmedia.HoldUnknown:
		fail("the library hold cannot be read"+reasonOf(h.Reason),
			"the control plane writes libraryhold.json into the state directory, and again at least every minute")
	default:
		fail("the library hold reads a state this bridge does not know",
			"update the bridge, or have the control plane write a library hold this version takes")
	}
	c.Summary = strings.Join(said, "; ")
	return c
}

// reasonOf is " (reason)", or nothing for none.
func reasonOf(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + reason + ")"
}
