//go:build linux

package directmedia

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The marker and the policy through the Reader and the real trust check
// (the plan's §4.2 to §4.6 and §7.3's "The state").

// TestEachRefusalOfTrustIsReportedByItsReasonAndElement: each untrusted case
// of the plan's §4.4, by its reason and the element where it was met. A
// refusal of the way, the directory or the marker makes the state untrusted
// and leaves the policy unread, whatever its file holds; the library hold
// is unknown for a refusal of the way or the directory, and its own where
// the marker alone is refused.
func TestEachRefusalOfTrustIsReportedByItsReasonAndElement(t *testing.T) {
	for _, tc := range []struct {
		name            string
		setup           func(f *fixture)
		reason, element string
	}{
		{"a marker the bridge could write", func(f *fixture) {
			chmod(f, filepath.Join(f.dir, MarkerFile), 0o644)
		}, ReasonWritable, ElementMarker},
		{"a marker that is a link", func(f *fixture) { f.link(MarkerFile) }, ReasonLink, ElementMarker},
		{"the directory the bridge could write", func(f *fixture) { chmod(f, f.dir, 0o755) }, ReasonWritable, ElementDirectory},
		{"a directory above it the bridge could write", func(f *fixture) {
			chmod(f, filepath.Join(f.top, "a"), 0o755)
		}, ReasonWritable, ElementWay},
		{"the directory the bridge owns, mode 0555", func(f *fixture) {
			f.root, f.bridge = f.dir, f.uid
		}, ReasonOwner, ElementDirectory},
		{"the directory the bridge owns and could write: owner, by the order", func(f *fixture) {
			f.root, f.bridge = f.dir, f.uid
			chmod(f, f.dir, 0o755)
		}, ReasonOwner, ElementDirectory},
		{"the way's first element the bridge's", func(f *fixture) { f.bridge = f.uid }, ReasonOwner, ElementWay},
		{"a state of an owner the owners do not name", func(f *fixture) { f.owners = []int{0} }, ReasonOwner, ElementDirectory},
		{"the state directory a link", func(f *fixture) {
			f.unseal()
			defer f.seal()
			real := filepath.Join(f.top, "a", "real")
			if err := os.Rename(f.dir, real); err != nil {
				f.t.Fatal(err)
			}
			if err := os.Symlink(real, f.dir); err != nil {
				f.t.Fatal(err)
			}
		}, ReasonLink, ElementDirectory},
		{"a state directory below a link", func(f *fixture) {
			f.unseal()
			defer f.seal()
			real := filepath.Join(f.top, "real")
			if err := os.Rename(filepath.Join(f.top, "a"), real); err != nil {
				f.t.Fatal(err)
			}
			if err := os.Symlink(real, filepath.Join(f.top, "a")); err != nil {
				f.t.Fatal(err)
			}
		}, ReasonLink, ElementWay},
		{"the directory missing", func(f *fixture) {
			f.unseal()
			defer f.seal()
			if err := os.RemoveAll(f.dir); err != nil {
				f.t.Fatal(err)
			}
		}, ReasonStateDir, ElementDirectory},
		{"a root run", func(f *fixture) { f.bridge = 0 }, ReasonWritable, ElementWay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
			tc.setup(f)
			s := f.reader(c, true).Poll()
			want := MarkerReading{State: StateUntrusted, Reason: tc.reason, Element: tc.element}
			if s.Marker != want {
				t.Errorf("the marker reads %+v, want %+v", s.Marker, want)
			}
			if !s.Marker.Migrated() {
				t.Error("an untrusted state's originals read as not migrated")
			}
			if s.Policy.Taken != nil || s.Policy.State != PolicyNone || s.Policy.Reason != tc.reason || s.Policy.Element != tc.element {
				t.Errorf("the policy reads %+v, want none and unread, with the marker's refusal", s.Policy)
			}
			if tc.element == ElementMarker {
				requireHold(t, s.Hold, HoldActive, 1)
			} else if s.Hold.State != HoldUnknown || s.Hold.Reason != tc.reason || s.Hold.Element != tc.element {
				t.Errorf("the hold reads %s (%q at %q), want unknown with the refusal", s.Hold.State, s.Hold.Reason, s.Hold.Element)
			}
		})
	}
}

// TestAMarkerNoOneMayReadIsJudgedForItsOwnerFirst: a migration.json at
// mode 0000 that the bridge's UID owns, or a third UID, beside a valid policy
// the signer owns, reads untrusted, owner at the marker, and no policy is
// taken: its owner is asked of a descriptor that needs no read (O_PATH),
// before the read its mode refuses. The read's refusal stays the kernel's;
// only the owner the marker's descriptor reports is the seam's. The same
// marker of the signer's own reads as not taken (unreadable), as a marker
// that is there and cannot be read does.
func TestAMarkerNoOneMayReadIsJudgedForItsOwnerFirst(t *testing.T) {
	for _, tc := range []struct {
		name   string
		owner  func(f *fixture) int
		marker MarkerReading
		policy bool
	}{
		{"the bridge's", func(f *fixture) int { return f.bridge },
			MarkerReading{State: StateUntrusted, Reason: ReasonOwner, Element: ElementMarker}, false},
		{"a third UID's", func(f *fixture) int { return f.uid + 2_000_000 },
			MarkerReading{State: StateUntrusted, Reason: ReasonOwner, Element: ElementMarker}, false},
		{"the signer's", func(f *fixture) int { return f.uid },
			MarkerReading{State: MigrationDirectEnabled, Reason: ReasonUnreadable}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			chmod(f, filepath.Join(f.dir, MarkerFile), 0)
			if _, err := os.ReadFile(filepath.Join(f.dir, MarkerFile)); err == nil {
				t.Fatal("a file of mode 0000 reads: this test needs the kernel to refuse it")
			}
			tr := f.trust()
			tr.OwnerFor = map[string]int{ElementMarker: tc.owner(f)}
			s := New(Config{StateDir: f.dir, DirectMedia: true, Owners: f.owners, Now: c.Now, Trust: tr}).Poll()
			if s.Marker != tc.marker {
				t.Errorf("the marker reads %+v, want %+v", s.Marker, tc.marker)
			}
			if got := s.Policy.Taken != nil; got != tc.policy {
				t.Errorf("a policy taken is %v, want %v: %+v", got, tc.policy, s.Policy)
			}
		})
	}
}

// TestAWriteProbeThatAnswersEPERMLeavesItsElementUntrusted: EPERM from the
// write probe, on an element statx does not show immutable, cannot be told
// from a security module's refusal, so the element is untrusted (writable),
// never read as one the bridge cannot write.
func TestAWriteProbeThatAnswersEPERMLeavesItsElementUntrusted(t *testing.T) {
	for _, element := range []string{ElementWay, ElementDirectory, ElementMarker} {
		t.Run(element, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationLocal))
			tr := f.trust()
			tr.AccessErr = map[string]error{element: unix.EPERM}
			s := New(Config{StateDir: f.dir, Owners: f.owners, Now: c.Now, Trust: tr}).Poll()
			want := MarkerReading{State: StateUntrusted, Reason: ReasonWritable, Element: element}
			if s.Marker != want {
				t.Errorf("the marker reads %+v, want %+v", s.Marker, want)
			}
		})
	}
}

// TestADirectoryThatGrantsOnlySearchIsJudged: the way and the state
// directory are opened as paths alone (O_PATH|O_DIRECTORY|O_NOFOLLOW), so a
// directory this process may enter and not list (mode 0111) is judged by its
// owner and its writes like any other, never refused for the read a walk does
// not need.
func TestADirectoryThatGrantsOnlySearchIsJudged(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationLocal))
	chmod(f, filepath.Join(f.top, "a"), 0o111)
	chmod(f, f.dir, 0o111)
	if m := f.reader(c, false).Poll().Marker; m.State != MigrationLocal || m.Reason != "" {
		t.Errorf("behind directories of mode 0111 the marker reads %+v, want local and taken", m)
	}
}

// TestAPolicyBesideAConfigurationThatCannotRunIsNeverCurrent: a valid policy
// taken beside a setting that cannot run is unvouched, never current, and
// stays the policy taken; with every setting able to run it is current.
func TestAPolicyBesideAConfigurationThatCannotRunIsNeverCurrent(t *testing.T) {
	for _, cannot := range [][]string{{"directMedia.enabled"}, {"directMedia.libraryRoot"}, nil} {
		t.Run(strings.Join(cannot, ","), func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
			f.putJSON(PolicyFile, policyDoc(c.Now(), 7, DeliveryDirect))
			s := New(Config{StateDir: f.dir, DirectMedia: true, Owners: f.owners, Now: c.Now, Trust: f.trust(), CannotRun: cannot}).Poll()
			if s.Policy.Taken == nil || s.Policy.Taken.Version != 7 {
				t.Fatalf("the policy taken is %+v, want version 7", s.Policy.Taken)
			}
			want, current := PolicyUnvouched, false
			if cannot == nil {
				want, current = PolicyCurrent, true
			}
			if s.Policy.State != want || s.PolicyCurrentAt(c.Now()) != current {
				t.Errorf("beside %v the policy reads %s, current %v; want %s, %v", cannot, s.Policy.State, s.PolicyCurrentAt(c.Now()), want, current)
			}
		})
	}
}

// TestAMarkerWhoseTrustCannotBeEstablishedIsUntrusted: on a reader's first
// poll, a marker whose path open fails (but for ENOENT, its absence) or whose
// path descriptor's first stat fails is untrusted (uninspectable, at the
// marker): its owner and its writes were never judged, so no trust is
// assumed, and the valid policy beside it is left unopened, none taken. The
// faults are the seam's (Trust.OpenErr, Trust.StatErr): no test can make the
// kernel give them.
func TestAMarkerWhoseTrustCannotBeEstablishedIsUntrusted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault func(tr *Trust)
	}{
		{"its first stat fails", func(tr *Trust) { tr.StatErr = map[string]error{ElementMarker: unix.EIO} }},
		{"its path open fails", func(tr *Trust) { tr.OpenErr = map[string]error{ElementMarker: unix.EMFILE} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			tr := f.trust()
			tc.fault(&tr)
			s := New(Config{StateDir: f.dir, DirectMedia: true, Owners: f.owners, Now: c.Now, Trust: tr}).Poll()
			if want := (MarkerReading{State: StateUntrusted, Reason: ReasonUninspectable, Element: ElementMarker}); s.Marker != want {
				t.Errorf("the marker reads %+v, want %+v", s.Marker, want)
			}
			if s.Policy.Taken != nil {
				t.Errorf("a policy was taken beside it: %+v", s.Policy)
			}
		})
	}
}

// TestAMarkerWhoseTrustCannotBeEstablishedOnALaterPollKeepsThePolicyTaken:
// a poll that took version 1, then a valid version 2 written, the library
// hold changed and the marker's first stat made to fail: the marker is
// untrusted (uninspectable), the policy file is left unopened, so version 1
// stays the policy taken and version 2 is not taken, and the library hold is
// read at that poll all the same. No policy is taken only on a cold start.
func TestAMarkerWhoseTrustCannotBeEstablishedOnALaterPollKeepsThePolicyTaken(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
	f.putJSON(HoldFile, holdDoc(c.Now(), 1, HoldActive, nil, 1))
	tr := f.trust()
	// The reader's copy of tr shares this map, so the fault set below
	// reaches its next poll.
	tr.StatErr = map[string]error{}
	r := New(Config{StateDir: f.dir, DirectMedia: true, Owners: f.owners, Now: c.Now, Trust: tr})
	first := r.Poll()
	if first.Marker.State != MigrationDirectEnabled || first.Marker.Reason != "" || first.Policy.Taken == nil || first.Policy.Taken.Version != 1 {
		t.Fatalf("the first poll reads %+v and %+v, want direct_enabled and version 1 taken", first.Marker, first.Policy)
	}
	c.advance(2 * time.Second)
	f.putJSON(PolicyFile, policyDoc(c.Now(), 2, DeliveryDirect))
	f.putJSON(HoldFile, holdDoc(c.Now(), 2, HoldHeld, []string{"fair_use"}, 2))
	tr.StatErr[ElementMarker] = unix.EIO
	s := r.Poll()
	if want := (MarkerReading{State: StateUntrusted, Reason: ReasonUninspectable, Element: ElementMarker}); s.Marker != want {
		t.Errorf("the marker reads %+v, want %+v", s.Marker, want)
	}
	if s.Policy.Taken == nil || s.Policy.Taken.Version != 1 {
		t.Errorf("the policy taken is %+v, want version 1 kept", s.Policy.Taken)
	}
	requireHold(t, s.Hold, HoldHeld, 2, "fair_use")
}

// chmod sets p's mode; the test's UID owns every entry, so the way need not
// be unsealed.
func chmod(f *fixture, p string, mode os.FileMode) {
	f.t.Helper()
	if err := os.Chmod(p, mode); err != nil {
		f.t.Fatal(err)
	}
}

// TestTheOwnersAreRootAndTheSignerAlone: with signerUID unset the state's
// owner is root alone, so a state written by another UID is owner; with
// signerUID that UID, it is trusted.
func TestTheOwnersAreRootAndTheSignerAlone(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationLocal))
	f.owners = []int{0}
	if m := f.reader(c, false).Poll().Marker; m.State != StateUntrusted || m.Reason != ReasonOwner || m.Element != ElementDirectory {
		t.Errorf("root alone: the marker reads %+v, want untrusted (owner at directory)", m)
	}
	f.owners = []int{0, f.uid}
	if m := f.reader(c, false).Poll().Marker; m.State != MigrationLocal || m.Reason != "" {
		t.Errorf("root and the signer: the marker reads %+v, want local and taken", m)
	}
}

// TestAStateDirectoryThatCannotRunIsUntrusted: a stateDir the shape check
// names is the state_dir refusal, nothing opened.
func TestAStateDirectoryThatCannotRunIsUntrusted(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationLocal))
	r := New(Config{StateDir: f.dir, Owners: f.owners, Now: c.Now, Trust: f.trust(), CannotRun: []string{"directMedia.stateDir"}})
	s := r.Poll()
	if s.Marker != (MarkerReading{State: StateUntrusted, Reason: ReasonStateDir, Element: ElementDirectory}) {
		t.Errorf("the marker reads %+v, want untrusted (state_dir)", s.Marker)
	}
	if s.Hold.State != HoldUnknown || s.Hold.Reason != ReasonStateDir {
		t.Errorf("the hold reads %s (%q), want unknown (state_dir)", s.Hold.State, s.Hold.Reason)
	}
}

// TestEachMarkerThatIsNotTakenReadsAsDirectEnabled: a marker that is there
// and is not taken reads as direct_enabled with its reason, and the policy
// is opened beside it.
func TestEachMarkerThatIsNotTakenReadsAsDirectEnabled(t *testing.T) {
	type doc = map[string]any
	for _, tc := range []struct {
		name   string
		change func(d doc)
		raw    string
		dir    bool
		reason string
	}{
		{name: "not JSON", raw: "migrated", reason: ReasonNotJSON},
		{name: "schema 2", change: func(d doc) { d["schema"] = 2 }, reason: ReasonSchemaUnknown},
		{name: "schema absent", change: func(d doc) { delete(d, "schema") }, reason: ReasonFieldInvalid},
		{name: "a migration out of its set", change: func(d doc) { d["migration"] = "migrated" }, reason: ReasonFieldInvalid},
		{name: "migration null", change: func(d doc) { d["migration"] = nil }, reason: ReasonFieldInvalid},
		{name: "migration absent", change: func(d doc) { delete(d, "migration") }, reason: ReasonFieldInvalid},
		{name: "since absent", change: func(d doc) { delete(d, "since") }, reason: ReasonFieldInvalid},
		{name: "since no time", change: func(d doc) { d["since"] = "yesterday" }, reason: ReasonFieldInvalid},
		{name: "a directory where the marker goes", dir: true, reason: ReasonUnreadable},
		{name: "past its bound", raw: strings.Repeat(" ", maxMarkerBytes+1), reason: ReasonUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			switch {
			case tc.dir:
				f.unseal()
				if err := os.Mkdir(filepath.Join(f.dir, MarkerFile), 0o555); err != nil {
					t.Fatal(err)
				}
				f.seal()
			case tc.raw != "":
				f.put(MarkerFile, []byte(tc.raw))
			default:
				d := markerDoc(MigrationLocal)
				tc.change(d)
				f.putJSON(MarkerFile, d)
			}
			s := f.reader(c, true).Poll()
			if s.Marker != (MarkerReading{State: MigrationDirectEnabled, Reason: tc.reason}) {
				t.Errorf("the marker reads %+v, want direct_enabled (%q)", s.Marker, tc.reason)
			}
			if s.Policy.Taken == nil || s.Policy.Taken.Version != 1 {
				t.Errorf("the policy beside it reads %+v, want version 1 taken", s.Policy)
			}
		})
	}
}

// TestAMigratedMarkerWithNoPolicyTakenStaysMigrated: no policy taken is
// never a tenant not migrated: the marker reads direct_enabled, its
// originals migrated, and the policy none, by its reason.
func TestAMigratedMarkerWithNoPolicyTakenStaysMigrated(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	s := f.reader(c, true).Poll()
	if s.Marker.State != MigrationDirectEnabled || s.Marker.Reason != "" || !s.Marker.Migrated() {
		t.Errorf("the marker reads %+v, want direct_enabled, taken and migrated", s.Marker)
	}
	if s.Policy != (PolicyReading{State: PolicyNone, Reason: ReasonMissing}) {
		t.Errorf("the policy reads %+v, want none (missing)", s.Policy)
	}
}

// TestATrustedMarkerThatIsNotMigratedLeavesEveryPolicyUnopened: a trusted
// local, copying or verified marker, or none in a trusted directory, beside
// a policy of each refused kind, hosted and mirror-only: the policy is not
// opened, so its trust never reaches the marker.
func TestATrustedMarkerThatIsNotMigratedLeavesEveryPolicyUnopened(t *testing.T) {
	policies := map[string]func(f *fixture, c *clock){
		"one the bridge could write": func(f *fixture, c *clock) {
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			chmod(f, filepath.Join(f.dir, PolicyFile), 0o666)
		},
		"a link": func(f *fixture, c *clock) {
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			f.link(PolicyFile)
		},
		"not JSON":  func(f *fixture, _ *clock) { f.put(PolicyFile, []byte("{")) },
		"schema 2":  func(f *fixture, _ *clock) { f.putJSON(PolicyFile, map[string]any{"schema": 2}) },
		"a current": func(f *fixture, c *clock) { f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect)) },
	}
	for _, m := range []Migration{MigrationLocal, MigrationCopying, MigrationVerified, ""} {
		for name, put := range policies {
			for _, hosted := range []bool{true, false} {
				t.Run(string(m)+"/"+name+"/"+map[bool]string{true: "hosted", false: "mirror"}[hosted], func(t *testing.T) {
					f, c := newFixture(t), newClock()
					want := MarkerReading{State: MigrationLocal, Reason: ReasonMissing}
					if m != "" {
						f.putJSON(MarkerFile, markerDoc(m))
						want = MarkerReading{State: m, Since: time.Date(2026, 11, 24, 11, 0, 0, 0, time.UTC)}
					}
					put(f, c)
					s := f.reader(c, hosted).Poll()
					if s.Marker.State != want.State || s.Marker.Reason != want.Reason || s.Marker.Element != "" || !s.Marker.Since.Equal(want.Since) {
						t.Errorf("the marker reads %+v, want %+v", s.Marker, want)
					}
					if s.Marker.Migrated() {
						t.Error("a trusted marker that is not migrated reads as migrated")
					}
					if s.Policy != (PolicyReading{State: PolicyNone}) {
						t.Errorf("the policy reads %+v, want none and unopened", s.Policy)
					}
				})
			}
		}
	}
}

// TestTheMarkerIsReadFirstAndThePolicyOnEntryToDirectEnabled: the two-poll
// test. A local marker leaves the policy unopened at the first poll; the
// poll that finds the marker direct_enabled reads the policy too, the file
// unchanged since the first.
func TestTheMarkerIsReadFirstAndThePolicyOnEntryToDirectEnabled(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationLocal))
	f.putJSON(PolicyFile, policyDoc(c.Now(), 9, DeliveryDirect))
	r := f.reader(c, true)
	if s := r.Poll(); s.Policy != (PolicyReading{State: PolicyNone}) {
		t.Fatalf("beside a local marker the policy reads %+v, want none and unopened", s.Policy)
	}
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	c.advance(2 * time.Second)
	s := r.Poll()
	if s.Marker.State != MigrationDirectEnabled || s.Policy.State != PolicyCurrent || s.Policy.Taken == nil || s.Policy.Taken.Version != 9 {
		t.Errorf("at the poll that finds direct_enabled: marker %+v, policy %+v; want version 9 current", s.Marker, s.Policy)
	}
}

// TestARefusedPolicyBesideADirectEnabledMarkerLeavesTheMarkerTrusted: the
// policy's own refusal of trust leaves no policy taken and the marker as it
// reads.
func TestARefusedPolicyBesideADirectEnabledMarkerLeavesTheMarkerTrusted(t *testing.T) {
	for name, break_ := range map[string]func(f *fixture){
		"one the bridge could write": func(f *fixture) { chmod(f, filepath.Join(f.dir, PolicyFile), 0o644) },
		"a link":                     func(f *fixture) { f.link(PolicyFile) },
	} {
		t.Run(name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
			f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
			break_(f)
			s := f.reader(c, true).Poll()
			if s.Marker.State != MigrationDirectEnabled || s.Marker.Reason != "" {
				t.Errorf("the marker reads %+v, want direct_enabled and taken", s.Marker)
			}
			if s.Policy.Taken != nil || s.Policy.Element != ElementPolicy || s.Policy.Reason == "" {
				t.Errorf("the policy reads %+v, want none taken, refused at policy", s.Policy)
			}
		})
	}
}

// TestEachPolicyThatIsNotTakenLeavesTheLastOneTaken: from a known start, a
// policy at version 42 with deliveryMode bridge taken, each replacement at
// version 43 that is not taken (each member absent, each null that is not
// its value, another schema, a version regressed or reused) is invalid by
// its reason, and version 42 stays in force, its rollback with it.
func TestEachPolicyThatIsNotTakenLeavesTheLastOneTaken(t *testing.T) {
	type doc = map[string]any
	cutoff := func(d doc) doc { return d["legacyCutoff"].(doc) }
	entry := func(d doc) doc { return d["publicationPending"].([]any)[0].(doc) }
	cases := []struct {
		name    string
		change  func(d doc)
		raw     string
		reason  string
		version int64
	}{
		{name: "schema 2", change: func(d doc) { d["schema"] = 2 }, reason: ReasonSchemaUnknown},
		{name: "not JSON", raw: "[]", reason: ReasonNotJSON},
		{name: "publicationPending null", change: func(d doc) { d["publicationPending"] = nil }, reason: ReasonFieldInvalid},
		{name: "inventoryGeneration null", change: func(d doc) { d["inventoryGeneration"] = nil }, reason: ReasonFieldInvalid},
		{name: "legacyCutoff's since null", change: func(d doc) { cutoff(d)["since"] = nil }, reason: ReasonFieldInvalid},
		{name: "legacyCutoff's minClientVersion null", change: func(d doc) { cutoff(d)["minClientVersion"] = nil }, reason: ReasonFieldInvalid},
		{name: "legacyCutoff's since absent", change: func(d doc) { delete(cutoff(d), "since") }, reason: ReasonFieldInvalid},
		{name: "legacyCutoff's minClientVersion absent", change: func(d doc) { delete(cutoff(d), "minClientVersion") }, reason: ReasonFieldInvalid},
		{name: "an entry's path null", change: func(d doc) { entry(d)["path"] = nil }, reason: ReasonFieldInvalid},
		{name: "an entry's path absent", change: func(d doc) { delete(entry(d), "path") }, reason: ReasonFieldInvalid},
		{name: "an entry's variant absent", change: func(d doc) { delete(entry(d), "variant") }, reason: ReasonFieldInvalid},
		{name: "a deliveryMode out of its set", change: func(d doc) { d["deliveryMode"] = "edge" }, reason: ReasonFieldInvalid},
		{name: "a lower version", version: 41, reason: ReasonVersionRegressed},
		{name: "the same version, another mode", version: 42, change: func(d doc) { d["deliveryMode"] = "direct" }, reason: ReasonVersionReused},
	}
	for _, m := range []string{"schema", "version", "issuedAt", "validUntil", "inventoryGeneration", "deliveryMode", "legacyCutoff", "publicationPending"} {
		cases = append(cases, struct {
			name    string
			change  func(d doc)
			raw     string
			reason  string
			version int64
		}{name: m + " absent", change: func(d doc) { delete(d, m) }, reason: ReasonFieldInvalid})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFixture(t), newClock()
			f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
			f.putJSON(PolicyFile, policyDoc(c.Now(), 42, DeliveryBridge))
			r := f.reader(c, true)
			if s := r.Poll(); s.Policy.Taken == nil || s.Policy.Taken.Version != 42 {
				t.Fatalf("the known start reads %+v", s.Policy)
			}
			if tc.raw != "" {
				f.put(PolicyFile, []byte(tc.raw))
			} else {
				v := tc.version
				if v == 0 {
					v = 43
				}
				d := policyDoc(c.Now(), v, DeliveryBridge)
				if tc.change != nil {
					tc.change(d)
				}
				f.putJSON(PolicyFile, d)
			}
			p := r.Poll().Policy
			if p.State != PolicyInvalid || p.Reason != tc.reason {
				t.Errorf("the replacement reads %s (%q), want invalid (%q)", p.State, p.Reason, tc.reason)
			}
			if p.Taken == nil || p.Taken.Version != 42 || p.Taken.DeliveryMode != DeliveryBridge {
				t.Errorf("the policy in force is %+v, want version 42's rollback", p.Taken)
			}
		})
	}
}

// TestAPolicyMemberTheBridgeDoesNotKnowIsIgnored, and a heartbeat at the same
// version is taken.
func TestAPolicyMemberTheBridgeDoesNotKnowIsIgnored(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	f.putJSON(PolicyFile, policyDoc(c.Now(), 42, DeliveryDirect))
	r := f.reader(c, true)
	r.Poll()
	c.advance(time.Minute)
	d := policyDoc(c.Now(), 42, DeliveryDirect)
	d["holds"] = []any{map[string]any{"id": "x"}}
	f.putJSON(PolicyFile, d)
	p := r.Poll().Policy
	if p.State != PolicyCurrent || p.Reason != "" || p.Taken.Version != 42 || !p.Taken.ValidUntil.Equal(c.Now().Add(10*time.Minute)) {
		t.Errorf("a heartbeat with a member the bridge does not know reads %+v, want taken, its validUntil moved", p)
	}
}

// TestThePolicyGoesStaleByTheClock: the policy taken stays in force past its
// validUntil, stale, and a replacement is taken at the next poll.
func TestThePolicyGoesStaleByTheClock(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	f.putJSON(PolicyFile, policyDoc(c.Now(), 1, DeliveryDirect))
	r := f.reader(c, true)
	if p := r.Poll().Policy; p.State != PolicyCurrent {
		t.Fatalf("a fresh policy reads %s", p.State)
	}
	c.advance(10 * time.Minute)
	p := r.Poll().Policy
	if p.State != PolicyStale || p.Taken == nil || p.Taken.CurrentAt(c.Now()) {
		t.Errorf("at its validUntil the policy reads %+v, want stale and in force", p)
	}
	f.putJSON(PolicyFile, policyDoc(c.Now(), 2, DeliveryDirect))
	if p := r.Poll().Policy; p.State != PolicyCurrent || p.Taken.Version != 2 {
		t.Errorf("a replacement reads %+v, want version 2 current", p)
	}
}

// TestATooLargePolicyIsNotRead: a file of 8 MiB and one byte is too_large.
func TestATooLargePolicyIsNotRead(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	f.put(PolicyFile, []byte(strings.Repeat(" ", maxPolicyBytes+1)))
	if p := f.reader(c, true).Poll().Policy; p.State != PolicyInvalid || p.Reason != ReasonTooLarge {
		t.Errorf("the policy reads %+v, want invalid (too_large)", p)
	}
}

// TestATrustRefusedPolicyReplacementKeepsTheLastAcceptedPolicy, on a live
// poll of the running watcher: a replacement the bridge's UID could write
// leaves the policy it took in force, refused for its trust; and where none
// was taken, none is, so every migrated original is refused.
func TestATrustRefusedPolicyReplacementKeepsTheLastAcceptedPolicy(t *testing.T) {
	f, c := newFixture(t), newClock()
	f.putJSON(MarkerFile, markerDoc(MigrationDirectEnabled))
	f.putJSON(PolicyFile, policyDoc(c.Now(), 42, DeliveryBridge))
	w := watch(t, f, c, true)
	if p := w.tick().Policy; p.Taken == nil || p.Taken.Version != 42 {
		t.Fatalf("the first poll reads %+v", p)
	}
	f.putJSON(PolicyFile, policyDoc(c.Now(), 43, DeliveryDirect))
	chmod(f, filepath.Join(f.dir, PolicyFile), 0o644)
	p := w.tick().Policy
	if p.State != PolicyInvalid || p.Reason != ReasonWritable || p.Element != ElementPolicy {
		t.Errorf("the replacement reads %s (%q at %q), want invalid (writable at policy)", p.State, p.Reason, p.Element)
	}
	if p.Taken == nil || p.Taken.Version != 42 || p.Taken.DeliveryMode != DeliveryBridge {
		t.Errorf("the policy in force is %+v, want version 42's", p.Taken)
	}
	if p := f.reader(c, true).Poll().Policy; p.Taken != nil {
		t.Errorf("a start beside the refused file takes %+v, want none", p.Taken)
	}
}
