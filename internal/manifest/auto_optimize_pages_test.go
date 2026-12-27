package manifest

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
)

// candidateList is one of the two lists the auto-optimize sweep reads a page
// at a time: its reader and its count, the statement of each, and how a test
// makes a row it holds and one it leaves out.
type candidateList struct {
	name       string
	list       func(*Store, context.Context, CandidatePosition, int, EligibilityOpts) ([]AutoOptimizeCandidate, error)
	count      func(*Store, context.Context, EligibilityOpts) (int, error)
	listSQL    string
	countSQL   string
	seedListed func(t *testing.T, s *Store, path string)
	seedOther  func(t *testing.T, s *Store, path string)
}

var candidateLists = []candidateList{
	{
		name:     "optimized copies",
		list:     (*Store).ListAutoOptimizeCandidates,
		count:    (*Store).CountAutoOptimizeCandidates,
		listSQL:  autoOptimizeCandidateSQL,
		countSQL: autoOptimizeCandidateCountSQL,
		seedListed: func(t *testing.T, s *Store, path string) {
			t.Helper()
			seedOptimizeTrack(t, s, path, 96000, 24, "FLAC", false)
		},
		seedOther: func(t *testing.T, s *Store, path string) {
			t.Helper()
			seedOptimizeTrack(t, s, path, 44100, 16, "FLAC", false)
		},
	},
	{
		name:     "superseded faithful renditions",
		list:     (*Store).ListSupersededPCMRenditions,
		count:    (*Store).CountSupersededPCMRenditions,
		listSQL:  supersededPCMRenditionSQL,
		countSQL: supersededPCMRenditionCountSQL,
		seedListed: func(t *testing.T, s *Store, path string) {
			t.Helper()
			seedDSDTrack(t, s, path, "DSF", 2822400, "", 300, 2)
			m, sz := trackRowMTimeAndSize(t, s, path)
			mustUpsertVariant(t, s, VariantRow{SourcePath: path, VariantID: "pcm-v1-176400-24", SampleRate: 176400, BitsPerSample: 24,
				SourceMTimeNS: m, SourceSize: sz, AppliedGainDB: fpk(4), SoxSettings: "{}"})
		},
		seedOther: func(t *testing.T, s *Store, path string) {
			t.Helper()
			seedDSDTrack(t, s, path, "DSF", 2822400, "", 300, 2)
		},
	},
}

// candidatePageOpts is the capability both lists are read under here: the
// second lists nothing while DSD renditions are off.
var candidatePageOpts = EligibilityOpts{DSDRender: true}

// readPages reads l from its top, size rows a page, until a page comes back
// short, and returns the paths in the order they came. ended is false for a
// list that still has a page after maxPages, as one whose every page starts
// over has.
func (l candidateList) readPages(t *testing.T, s *Store, size, maxPages int) (paths []string, ended bool) {
	t.Helper()
	var after CandidatePosition
	for range maxPages {
		page, err := l.list(s, context.Background(), after, size, candidatePageOpts)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page {
			paths = append(paths, c.Path)
		}
		if len(page) < size {
			return paths, true
		}
		after = page[len(page)-1].Position()
	}
	return paths, false
}

// TestCandidatePagesJoinIntoTheWholeList reads both lists at every page size
// over rows that share stamps, as the rows of one scan batch do, with rows the
// list leaves out among them: the pages one after another are the whole list,
// newest stamp first and by path within one, each row once, and the count is
// the whole list's length (backlog B1861). The newest stamp is the largest the
// column holds, so the first page's bound is shown to leave no row out.
func TestCandidatePagesJoinIntoTheWholeList(t *testing.T) {
	stamps := map[string]int64{"C": math.MaxInt64, "A": 200, "B": 100}
	want := []string{"C/1", "C/2", "A/1", "A/2", "A/3", "B/1", "B/2"}
	for _, l := range candidateLists {
		t.Run(l.name, func(t *testing.T) {
			s := openTempStore(t)
			// In neither order the list could be read in.
			for _, path := range []string{"A/3", "B/2", "C/2", "A/1", "B/1", "A/2", "C/1"} {
				l.seedListed(t, s, path)
			}
			for _, path := range []string{"A/0", "A/2-other", "B/1-other", "C/1-other", "C/3"} {
				l.seedOther(t, s, path)
			}
			for folder, at := range stamps {
				if _, err := s.db.Exec(`UPDATE tracks SET indexed_at = ? WHERE substr(path, 1, 1) = ?`, at, folder); err != nil {
					t.Fatal(err)
				}
			}

			for size := 1; size <= len(want)+1; size++ {
				got, ended := l.readPages(t, s, size, len(want)+2)
				if !ended || !slices.Equal(got, want) {
					t.Errorf("pages of %d: %v, ended = %t; want %v", size, got, ended, want)
				}
			}
			if n, err := l.count(s, context.Background(), candidatePageOpts); err != nil || n != len(want) {
				t.Errorf("count = %d, %v; want the whole list's %d", n, err, len(want))
			}
		})
	}
}

// TestCandidatePagesSearchTheStampsIndex pins what keeps a sweep over a large
// library linear (backlog B1861): in both lists' statements, and in the counts
// that wrap them, tracks is SEARCHed through idx_tracks_indexed with the page's
// stamp as its bound, so a page begins where the last one ended. The control
// is the list's statement without its plain range term: the tie-break alone
// leaves the planner a SCAN that passes every newer row on every page.
//
// Rows of one stamp are still sorted by path as they are read ("LAST TERM"):
// the index holds the stamp alone. A sort of the whole list would say
// "FOR ORDER BY".
func TestCandidatePagesSearchTheStampsIndex(t *testing.T) {
	const (
		search    = "SEARCH t USING INDEX idx_tracks_indexed (indexed_at<?)"
		rangeTerm = "t.indexed_at <= ? AND "
	)
	s := openTempStore(t)
	// bad says what a plan does with tracks other than the one search.
	bad := func(plan string) bool {
		for _, step := range strings.Split(plan, " | ") {
			if step == "SCAN t" || strings.HasPrefix(step, "SCAN t ") || step == "MULTI-INDEX OR" || step == "USE TEMP B-TREE FOR ORDER BY" {
				return true
			}
		}
		return !strings.Contains(plan, search)
	}
	for _, l := range candidateLists {
		t.Run(l.name, func(t *testing.T) {
			for _, after := range []CandidatePosition{{}, {IndexedAt: 1_700_000_000_000_000_000, Path: "Artist/Album/01.flac"}} {
				binds := s.candidateBinds(after, candidatePageOpts, 500)
				for what, query := range map[string]string{"list": l.listSQL, "count": l.countSQL} {
					if plan := explainPlan(t, s, query, binds...); bad(plan) {
						t.Errorf("the %s after %+v: plan %q, want %q and no scan of tracks", what, after, plan, search)
					}
				}
			}
			if strings.Count(l.listSQL, rangeTerm) != 1 {
				t.Fatalf("the statement holds %q %d times, want once: the control below takes it out", rangeTerm, strings.Count(l.listSQL, rangeTerm))
			}
			binds := s.candidateBinds(CandidatePosition{IndexedAt: 1, Path: "p"}, candidatePageOpts, 500)[1:]
			if plan := explainPlan(t, s, strings.Replace(l.listSQL, rangeTerm, "", 1), binds...); !bad(plan) {
				t.Errorf("control: with no range term the plan is still %q, so the search above shows nothing", plan)
			}
		})
	}
}
