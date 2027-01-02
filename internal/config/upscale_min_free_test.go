package config

import (
	"math"
	"testing"
)

// TestWhatAConversionLeavesFreeIsReadFromTheFile: upscale.minFreeBytes as
// bridge.yaml spells it. Missing, 0 and a negative number are 1 GiB, and any
// other number is itself, the largest included. The automatic sweep's floor
// is another key of the same name one level down, and neither moves the
// other.
func TestWhatAConversionLeavesFreeIsReadFromTheFile(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		want       int64
	}{
		{"missing", "", 1 << 30},
		{"0", "  minFreeBytes: 0\n", 1 << 30},
		{"negative", "  minFreeBytes: -5368709120\n", 1 << 30},
		{"one byte", "  minFreeBytes: 1\n", 1},
		{"10 GiB", "  minFreeBytes: 10737418240\n", 10 << 30},
		{"the largest number", "  minFreeBytes: 9223372036854775807\n", math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := writeConfig(t, "libraryRoots:\n  - {{LIBRARY_ROOT}}\nupscale:\n  enabled: true\n"+tc.line+
				"  autoOptimize:\n    minFreeBytes: 7\n")
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.Upscale.EffectiveMinFreeBytes(); got != tc.want {
				t.Errorf("what a conversion leaves free = %d, want %d", got, tc.want)
			}
			if got := cfg.Upscale.AutoOptimize.EffectiveMinFreeBytes(); got != 7 {
				t.Errorf("the automatic sweep's floor = %d, want its own 7", got)
			}
		})
	}
}
