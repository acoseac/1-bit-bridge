package main

// The long forms of the trial of the copy to 1-bit Cloud. How they are run is
// said at the head of cloud_copy_trial_linux_test.go.

import (
	"fmt"
	"strings"
	"testing"
)

// TestCloudCopyTrialLong is every trial at its whole length. Each has the two
// bridges to itself, so as many run at once as -parallel says.
func TestCloudCopyTrialLong(t *testing.T) {
	if *cloudTrialForm != "long" {
		t.Skip("the long forms of the trial run with -cloudtrial=long alone")
	}
	program := trialProgram(t, trialFolder(t))
	for _, c := range []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"interruptions", trialManyInterruptions},
	} {
		t.Run(strings.ReplaceAll(c.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			c.run(t, program)
		})
	}
}

// trialManyInterruptions is 120 runs, twelve on each of ten pairs of bridges.
func trialManyInterruptions(t *testing.T, program string) {
	for pair := range uint64(10) {
		t.Run(fmt.Sprintf("pair_%d", pair), func(t *testing.T) {
			t.Parallel()
			var seeds []uint64
			for i := range uint64(12) {
				seeds = append(seeds, 1000+pair*12+i)
			}
			trialInterrupted(seeds...)(t, program)
		})
	}
}
