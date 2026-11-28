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

// directMediaDoctorTrust is the doctors' trust check's seam: zero, the
// process's own, in production; a test sets it and puts it back.
var directMediaDoctorTrust directmedia.Trust

// doctorDirectMedia is doctor.Deps.DirectMedia for cfg (backlog B1004 PR
// 3a), the one source for bridge doctor and the console's doctor: nothing
// where directMedia.enabled and mirror.enabled are both off; else one line
// from one read of the state directory, as the process the doctor runs in
// sees it, which says what cannot run and why the state is not trusted.
func doctorDirectMedia(cfg *config.Config) func(context.Context) []doctor.Check {
	return func(context.Context) []doctor.Check {
		if !cfg.DirectMedia.Enabled && !cfg.Mirror.Enabled {
			return nil
		}
		s := directmedia.New(directmedia.Config{
			StateDir: cfg.DirectMedia.StateDir, DirectMedia: cfg.DirectMedia.Enabled,
			Owners: cfg.DirectMediaOwners(), CannotRun: cfg.DirectMediaCannotRun(),
			Trust: directMediaDoctorTrust,
		}).Poll()
		uid := os.Geteuid()
		if directMediaDoctorTrust.BridgeUID != nil {
			uid = *directMediaDoctorTrust.BridgeUID
		}
		return []doctor.Check{directMediaCheck(cfg, s, uid == 0)}
	}
}

// directMediaCheck is the line for cfg and a reading s, made by a process
// that runs as root where root is set: a fail for a setting that cannot
// run, an untrusted state, no policy or a stale one beside a migrated
// marker, and a library hold that cannot be read, each of which refuses;
// a warn for a library held or being deleted; ok otherwise. It names
// settings and states, never a path or a value.
func directMediaCheck(cfg *config.Config, s *directmedia.Snapshot, root bool) doctor.Check {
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
	said = append(said, strings.Join(on, ", "))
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
	case m.State == directmedia.StateUntrusted && m.Reason == directmedia.ReasonStateDir:
		fail("the state is untrusted: directMedia.stateDir names no directory the bridge can reach ("+m.Element+")",
			"the control plane makes the state directory when it provisions the tenant: check directMedia.stateDir")
	case m.State == directmedia.StateUntrusted:
		fail(fmt.Sprintf("the state is untrusted: %s at the %s", m.Reason, m.Element),
			"the state directory, every directory above it and its files must be owned by root or signerUID, refuse the bridge's user's writes, and be reached through no link")
	case m.Reason != "" && m.Reason != directmedia.ReasonMissing:
		said = append(said, fmt.Sprintf("the marker is not taken (%s) and reads as direct_enabled", m.Reason))
	default:
		said = append(said, "the marker reads "+string(m.State))
	}
	if cfg.DirectMedia.Enabled && m.Migrated() {
		p := s.Policy
		switch {
		case p.Taken == nil:
			fail("no policy taken"+reasonOf(p.Reason)+": every migrated original is refused",
				"the control plane writes the policy before the marker reads direct_enabled, and again at least every minute")
		case p.State == directmedia.PolicyStale:
			fail(fmt.Sprintf("policy version %d is stale: the eligible class is refused", p.Taken.Version),
				"the control plane writes the policy again at least every minute")
		case p.State == directmedia.PolicyInvalid:
			warn(fmt.Sprintf("the newest policy is not taken (%s); version %d stays in force", p.Reason, p.Taken.Version),
				"the control plane writes a policy the bridge can take, at a version above the one taken")
		default:
			said = append(said, fmt.Sprintf("policy version %d current", p.Taken.Version))
		}
	}
	switch h := s.Hold; h.State {
	case directmedia.HoldUnknown:
		fail("the library hold cannot be read"+reasonOf(h.Reason)+": its routes refuse",
			"the control plane writes libraryhold.json into the state directory, and again at least every minute")
	case directmedia.HoldHeld:
		warn("the library is held ("+strings.Join(h.Reasons, ", ")+")", "the control plane releases the hold")
	case directmedia.HoldDeleting:
		warn("the library is being deleted", "the control plane deletes the library")
	default:
		said = append(said, fmt.Sprintf("the library hold active at epoch %d", h.Epoch))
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
