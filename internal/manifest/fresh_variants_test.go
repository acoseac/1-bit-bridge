package manifest

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// TestFreshVariantsAreAllVariantsLessTheStaleOnes: FreshVariants answers the
// renditions made from the version of their source that the track's row records,
// whole and in AllVariants' order. One stale by its time alone, one stale by its
// size alone and one that carries another track's stamp are left out, and
// AllVariants goes on answering all six.
func TestFreshVariantsAreAllVariantsLessTheStaleOnes(t *testing.T) {
	s := openTempStore(t)
	ctx := context.Background()

	type stamp struct{ mtimeNS, size int64 }
	const first, second = "Glasswing/01.dsf", "Glasswing/02.dsf"
	one, two := stamp{1_700_000_000_000_000_000, 1_000_000}, stamp{1_700_000_060_000_000_000, 2_000_000}
	for path, now := range map[string]stamp{first: one, second: two} {
		if err := s.UpsertTrack(ctx, &Track{Path: path, Size: now.size, ModTime: time.Unix(0, now.mtimeNS)}); err != nil {
			t.Fatal(err)
		}
	}

	var all, fresh []VariantRow // in the order they are answered in, by path and then by id
	for i, c := range []struct {
		path, id   string
		madeFrom   stamp
		gain, peak *float64
		fresh      bool
	}{
		{first, "pcm-v2-176400-24", one, ptrF(4.8), ptrF(-5.8), true},
		{first, "pcm-v2-352800-24", stamp{one.mtimeNS + 1, one.size}, nil, nil, false},
		{first, "pcm-v2-44100-16", two, nil, nil, false},
		{first, "pcm-v2-88200-24", one, ptrF(0), ptrF(-0.4), true},
		{second, "pcm-v2-176400-24", stamp{two.mtimeNS, two.size + 1}, nil, nil, false},
		{second, "pcm-v2-88200-24", two, nil, nil, true},
	} {
		// The numbers are no real rendition's: each differs from row to row, so
		// that a column read into another's place shows.
		row := VariantRow{
			SourcePath: c.path, VariantID: c.id, SidecarPath: fmt.Sprintf("/copies/%d.flac", i), Format: "flac",
			SampleRate: 1000 + i, BitsPerSample: 10 + i, SizeBytes: int64(2000 + i),
			SourceMTimeNS: c.madeFrom.mtimeNS, SourceSize: c.madeFrom.size,
			SoxSettings: fmt.Sprintf(`{"n":%d}`, i), CreatedAt: int64(3000 + i),
			AppliedGainDB: c.gain, TruePeakDBTP: c.peak,
		}
		all = append(all, row)
		if c.fresh {
			fresh = append(fresh, row)
		}
	}
	for _, i := range []int{5, 1, 3, 4, 0, 2} {
		if err := s.UpsertVariant(ctx, all[i]); err != nil {
			t.Fatal(err)
		}
	}

	for _, reader := range []struct {
		name string
		read func(context.Context) ([]VariantRow, error)
		want []VariantRow
	}{
		{"AllVariants", s.AllVariants, all},
		{"FreshVariants", s.FreshVariants, fresh},
	} {
		got, err := reader.read(ctx)
		if err != nil {
			t.Fatalf("%s: %v", reader.name, err)
		}
		if !reflect.DeepEqual(got, reader.want) {
			t.Errorf("%s answers\n%s\nwant\n%s", reader.name, variantLines(got), variantLines(reader.want))
		}
	}
}

// variantLines prints each row on a line of its own, its gain facts by value.
func variantLines(rows []VariantRow) string {
	out := fmt.Sprintf("%d rows", len(rows))
	for _, r := range rows {
		gain, peak := "none", "none"
		if r.AppliedGainDB != nil {
			gain = fmt.Sprint(*r.AppliedGainDB)
		}
		if r.TruePeakDBTP != nil {
			peak = fmt.Sprint(*r.TruePeakDBTP)
		}
		r.AppliedGainDB, r.TruePeakDBTP = nil, nil
		out += fmt.Sprintf("\n  %+v, gain %s, peak %s", r, gain, peak)
	}
	return out
}
