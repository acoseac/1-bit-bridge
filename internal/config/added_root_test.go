package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The variables of the two output folders.
const (
	copiesVariable = "BRIDGE_UPSCALE_VARIANTS_DIR"
	renderVariable = "BRIDGE_UPSCALE_TEMP_DIR"
)

// TestCheckAddedRootLooksUpEachOutputFolderOnce: a lookup can wait on a disk,
// and the console makes one while it holds its locks, so the question looks up
// a folder the config and a variable both name once, and a setting that
// neither gives never (backlog B1865).
func TestCheckAddedRootLooksUpEachOutputFolderOnce(t *testing.T) {
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	both := UpscaleConfig{VariantsDir: in("copies"), TempDir: in("render")}
	for _, tc := range []struct {
		name           string
		held           UpscaleConfig // the folders the config holds
		copies, render string        // the folders the variables name
		want           []string      // the folders looked up
	}{
		{"nothing set", UpscaleConfig{}, "", "", nil},
		{"no variable", both, "", "", []string{in("copies"), in("render")}},
		{"variables that name what the config holds", both, in("copies"), "render", []string{in("copies"), in("render")}},
		{"variables that name others", both, in("copies2"), "render2",
			[]string{in("copies"), in("copies2"), in("render"), in("render2")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(copiesVariable, tc.copies)
			t.Setenv(renderVariable, tc.render)
			var asked []string
			t.Cleanup(SetRootContainmentForTest(func(candidate string, _ []string) string {
				asked = append(asked, candidate)
				return ""
			}))
			c := &Config{Upscale: tc.held}
			if err := c.CheckAddedRoot(in("bridge.yaml"), in("added")); err != nil {
				t.Errorf("CheckAddedRoot refused a folder that holds neither: %v", err)
			}
			if !slices.Equal(asked, tc.want) {
				t.Errorf("CheckAddedRoot looked up %q, want %q", asked, tc.want)
			}
		})
	}
}

// TestCheckAddedRootRefusesTheFolderAVariableNames: a folder that holds what a
// variable alone names is refused for that setting, though the config names
// another folder (backlog B1865). No route changes upscale.tempDir, so for that
// setting this is the one test of a config that differs from its variable.
func TestCheckAddedRootRefusesTheFolderAVariableNames(t *testing.T) {
	for _, tc := range []struct{ variable, setting string }{
		{copiesVariable, "upscale.variantsDir"},
		{renderVariable, "upscale.tempDir"},
	} {
		t.Run(tc.setting, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv(tc.variable, filepath.Join("audio", "output"))
			elsewhere := filepath.Join(dir, "elsewhere")
			c := &Config{Upscale: UpscaleConfig{VariantsDir: elsewhere, TempDir: elsewhere}}
			err := c.CheckAddedRoot(filepath.Join(dir, "bridge.yaml"), filepath.Join(dir, "audio"))
			if err == nil || !strings.Contains(err.Error(), "("+tc.setting+")") {
				t.Errorf("CheckAddedRoot answered %v, want a refusal that names %s", err, tc.setting)
			}
		})
	}
}
