package directmedia

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/logging/loggingtest"
)

// TestAMissingHoldIsWarnedOfOnlyWhereItIsAsked: the log's line for a library
// hold that is missing is at Info beside a policy taken without a legacy
// cutoff, at Warn once a policy with one is taken, in force or still to
// come, though the hold's state and reason are what they were, and at Info
// again once a policy drops it; each change is said once, however many polls
// find it. A hold that is stale, malformed or untrusted is a warning beside
// the same policy, and so is a missing one where no policy was taken, where
// a newest policy is not taken and the one in force has a cutoff, and, with
// the mirror or the hosted-tenant hold on (HoldByCutoffAlone unset),
// whatever the policy.
func TestAMissingHoldIsWarnedOfOnlyWhereItIsAsked(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	cutoff := func(at time.Duration) *Cutoff { return &Cutoff{Since: now.Add(at), MinClientVersion: "2.4"} }
	taken := func(version int64, c *Cutoff) PolicyReading {
		return PolicyReading{State: PolicyCurrent, Taken: &Policy{Version: version, IssuedAt: now,
			ValidUntil: now.Add(10 * time.Minute), DeliveryMode: DeliveryDirect, LegacyCutoff: c}}
	}
	rejected := taken(8, cutoff(-time.Hour))
	rejected.State, rejected.Reason = PolicyInvalid, ReasonVersionRegressed
	missing := Hold{State: HoldUnknown, Reason: ReasonMissing}
	type poll struct {
		policy PolicyReading
		hold   Hold
		says   string
	}
	const info, warn = "INFO missing", "WARN missing"
	for _, tc := range []struct {
		name        string
		cutoffAlone bool
		polls       []poll
	}{
		{"a cutoff that comes and goes", true, []poll{
			{taken(7, nil), missing, info}, {taken(7, nil), missing, ""},
			{taken(8, cutoff(-time.Hour)), missing, warn}, {taken(8, cutoff(-time.Hour)), missing, ""},
			{taken(9, nil), missing, info}, {taken(9, nil), missing, ""},
		}},
		{"a cutoff that starts later", true, []poll{{taken(7, nil), missing, info}, {taken(8, cutoff(time.Hour)), missing, warn}}},
		{"no policy taken", true, []poll{{PolicyReading{State: PolicyNone, Reason: ReasonMissing}, missing, warn}}},
		{"a newest policy not taken beside a cutoff in force", true, []poll{{rejected, missing, warn}, {rejected, missing, ""}}},
		{"a hold there that is not taken", true, []poll{
			{taken(7, nil), Hold{State: HoldUnknown, Reason: ReasonStale}, "WARN stale"},
			{taken(7, nil), missing, info},
			{taken(7, nil), Hold{State: HoldUnknown, Reason: ReasonNotJSON}, "WARN not_json"},
			{taken(7, nil), Hold{State: HoldUnknown, Reason: ReasonWritable, Element: ElementHold}, "WARN writable"},
			{taken(7, nil), missing, info},
		}},
		{"the mirror or the hosted-tenant hold on", false, []poll{
			{taken(7, nil), missing, warn}, {taken(8, cutoff(-time.Hour)), missing, ""}, {taken(9, nil), missing, ""},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := loggingtest.NewRecorder()
			r := New(Config{HoldByCutoffAlone: tc.cutoffAlone})
			r.log = rec.Logger()
			var got, want []string
			for i, p := range tc.polls {
				before := len(rec.All())
				r.say(&Snapshot{PolledAt: now, Marker: MarkerReading{State: MigrationDirectEnabled}, Policy: p.policy, Hold: p.hold})
				said := ""
				for _, l := range rec.All()[before:] {
					if !strings.Contains(l, "file=library hold ") {
						continue
					}
					if said != "" {
						t.Errorf("poll %d says the hold twice", i+1)
					}
					said = strings.Fields(l)[0] + " " + strings.Fields(strings.SplitN(l, "reason=", 2)[1])[0]
				}
				got, want = append(got, said), append(want, p.says)
			}
			if !slices.Equal(got, want) {
				t.Errorf("the polls say of the hold\n%q, want\n%q", got, want)
			}
		})
	}
}
