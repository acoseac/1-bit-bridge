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
		{"presses", trialEachPress},
		{"line that stands still", trialStandsStill},
		{"slow store", trialSlowStore},
		{"changes", trialEachChange},
		{"edges of a size", trialEdges},
		{"five gigabytes", trialFiveGigabytes},
		{"many files", trialManyFiles},
		{"slow line", trialSlowLine(1<<20, 1)},
	} {
		t.Run(strings.ReplaceAll(c.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			c.run(t, program)
		})
	}
}

// trialEachPress is every press at every place, one pair of bridges for each.
func trialEachPress(t *testing.T, program string) {
	for _, k := range trialPresses {
		t.Run(strings.ReplaceAll(k.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			trialPressed(k)(t, program)
		})
	}
}

// trialEachChange is every change of a file and of a folder at every moment, one
// pair of bridges for each moment of a file and for each change of a folder.
func trialEachChange(t *testing.T, program string) {
	for _, at := range trialMoments {
		t.Run("a_file_"+strings.ReplaceAll(at.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			trialFilesChange(at)(t, program)
		})
	}
	for _, k := range trialFolderChanges {
		t.Run(strings.ReplaceAll(k.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			trialFolderChanged(k)(t, program)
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
