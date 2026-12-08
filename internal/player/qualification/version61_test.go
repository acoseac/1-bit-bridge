package qualification

import (
	"os"
	"path/filepath"
	"testing"
)

// TestTheHarnessReadersRefuseVersion61: the harness's readers take no record,
// report, experiment or contact that states 61, the version this build skips
// (B1174F7): the parked B1174 build states 61 too, for other harness
// behaviour, and the readers check a report's BuildSHA for its form alone.
// ReadApproval, ReadCandidate, CheckDoPExperiments and Contact.Validate each
// refuse as stale what states 61 whole, and a record at Version holding one
// part that states 61, each reader in a subtest of its own; the legacy
// reader, the migration's, still takes 61, between LegacyVersion and Version.
func TestTheHarnessReadersRefuseVersion61(t *testing.T) {
	at61 := func(r map[string]any) { r["QualificationVersion"] = 61 }
	t.Run("approval", func(t *testing.T) {
		dir, _, id := versioned(t, "native", 61)
		_, e := ReadApproval(dir, "approved.json", id)
		refusedAs(t, e, "stale approval version", ErrStaleVersion)
	})
	t.Run("candidate", func(t *testing.T) {
		dir, a, id := versioned(t, "native", 61)
		a.Body.Confirmation = "CLI candidate; not approved"
		a.SHA256 = Digest(a.Body)
		writeApproval(t, dir, a)
		_, e := ReadCandidate(dir, "approved.json", id)
		refusedAs(t, e, "stale approval version", ErrStaleVersion)
	})
	t.Run("dop_experiments", func(t *testing.T) {
		dir, a, id := versioned(t, "dop_experiments", 61)
		var refs []Evidence
		for _, state := range []string{"nonzero-attenuation", "restored"} {
			name := "experiment-" + state + ".json"
			b, e := os.ReadFile(filepath.Join(dir, name))
			if e != nil {
				t.Fatal(e)
			}
			refs = append(refs, Evidence{Path: name, SHA256: hashBytes(b)})
		}
		refusedAs(t, CheckDoPExperiments(dir, refs, a.Body.Policies[0].Tuple, id, a.Body.ManifestHash, a.Body.Environment), "DoP experiment context mismatch", ErrStaleVersion)
	})
	t.Run("contact", func(t *testing.T) {
		tuple := Tuple{Transport: "dop", Format: "S32_LE", BitRate: 2822400, Pause: "kernel"}
		attach := Attachment{BootID: "boot", Port: "port", Manufacturer: "m", Product: "p", BCDDevice: "1", DevNum: 1}
		c := Contact{SchemaVersion: 3, QualificationVersion: 61, Device: new(int), Subdevice: new(int), Tuple: tuple, Attachment: attach, MixerHash: "m", ManifestHash: "f", KnobPosition: "1", PCMAudible: PCMConfirmation, DSDMatched: DSDConfirmation, DoP: dopObserved()}
		refusedAs(t, c.Validate(tuple, attach, 0, 0, "m", "f"), "contact version mismatch", ErrStaleVersion)
	})
	// One part at 61 in a record at Version: the record's own version passes,
	// so the reader comes to the part's.
	t.Run("matrix_report", func(t *testing.T) {
		for _, name := range []string{"approval", "candidate"} {
			t.Run(name, func(t *testing.T) {
				dir, a, id := versioned(t, "native", Version)
				rewriteReport(t, dir, &a.Body.Policies[0].Matrix, at61)
				read := ReadApproval
				if name == "candidate" {
					a.Body.Confirmation, read = "CLI candidate; not approved", ReadCandidate
				}
				a.SHA256 = Digest(a.Body)
				writeApproval(t, dir, a)
				_, e := read(dir, "approved.json", id)
				refusedAs(t, e, "report does not execute approved policy", ErrStaleVersion)
			})
		}
	})
	t.Run("lifecycle_report", func(t *testing.T) {
		dir, a, id := versioned(t, "native", Version)
		rewriteReport(t, dir, &a.Body.Policies[0].Lifecycle, at61)
		a.SHA256 = Digest(a.Body)
		writeApproval(t, dir, a)
		_, e := ReadApproval(dir, "approved.json", id)
		refusedAs(t, e, "report does not execute approved policy", ErrStaleVersion)
	})
	t.Run("transition_report", func(t *testing.T) {
		dir, a, id := versioned(t, "transition", Version)
		rewriteReport(t, dir, &a.Body.Transitions[0], at61)
		a.SHA256 = Digest(a.Body)
		writeApproval(t, dir, a)
		_, e := ReadApproval(dir, "approved.json", id)
		refusedAs(t, e, "transition report does not execute approved policies", ErrStaleVersion)
	})
	t.Run("dop_experiment_contact", func(t *testing.T) {
		dir, a, id := dopExperimentFixture(t, func(state string, r *executedReport) {
			r.QualificationVersion, r.Contact.QualificationVersion = Version, Version
			if state == "restored" {
				r.Contact.QualificationVersion = 61
			}
		})
		var refs []Evidence
		for _, state := range []string{"nonzero-attenuation", "restored"} {
			name := "experiment-" + state + ".json"
			b, e := os.ReadFile(filepath.Join(dir, name))
			if e != nil {
				t.Fatal(e)
			}
			refs = append(refs, Evidence{Path: name, SHA256: hashBytes(b)})
		}
		refusedAs(t, CheckDoPExperiments(dir, refs, a.Body.Policies[0].Tuple, id, a.Body.ManifestHash, a.Body.Environment), "contact version mismatch", ErrStaleVersion)
	})
	t.Run("legacy_accepts_61", func(t *testing.T) {
		dir, _, id := versioned(t, "native", 61)
		if _, e := ReadLegacyApproval(dir, "approved.json", id, SameIdentity); e != nil {
			t.Fatalf("the legacy reader refused a record of version 61, between %d and %d: %v", LegacyVersion, Version, e)
		}
	})
}
