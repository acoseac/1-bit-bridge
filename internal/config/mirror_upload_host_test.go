package config

import (
	"slices"
	"testing"
)

// TestAnUploadHostThatCannotRunLeavesTheHostedHalfCurrent: the hosted half's
// settings are judged without the mirror's upload host, whatever the mirror's
// switch says, so an upload host that cannot run leaves a hosted policy
// current; the mirror's own check refuses it while the mirror is on.
func TestAnUploadHostThatCannotRunLeavesTheHostedHalfCurrent(t *testing.T) {
	lib := absTestPath("srv", "music")
	uid := 990
	hosted := DirectMediaConfig{
		Enabled: true, ResolverEnabled: true, LibraryRoot: lib, StateDir: absTestPath("run", "dm", "state"),
		MetricsSocket: absTestPath("run", "dm", "m.sock"), SignerSocket: absTestPath("run", "signer", "t.sock"),
		SignerUID: &uid, CapabilityHost: "media.example",
	}
	for _, on := range []bool{false, true} {
		cfg := &Config{LibraryRoots: []string{lib}, DirectMedia: hosted, Mirror: MirrorConfig{Enabled: on, UploadHost: "192.0.2.1"}}
		if got := cfg.DirectMediaCannotRun(); got != nil {
			t.Errorf("mirror on %v: the hosted half cannot run = %v, want nothing", on, got)
		}
		var want []string
		if on {
			want = []string{"mirror.uploadHost"}
		}
		if got := cfg.MirrorCannotRun(); !slices.Equal(got, want) {
			t.Errorf("mirror on %v: the mirror cannot run = %v, want %v", on, got, want)
		}
	}
}

// TestAnUploadHostTheFileAloneWritesIsNone: mirror.uploadHost is the
// environment's alone, so a value bridge.yaml writes, its variable unset,
// is no upload host, and the mirror cannot run.
func TestAnUploadHostTheFileAloneWritesIsNone(t *testing.T) {
	clearDirectMediaEnv(t)
	t.Setenv("BRIDGE_MIRROR_ENABLED", "true")
	t.Setenv("BRIDGE_DIRECT_MEDIA_STATE_DIR", absTestPath("run", "dm", "state"))
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_SOCKET", absTestPath("run", "signer", "t.sock"))
	t.Setenv("BRIDGE_DIRECT_MEDIA_SIGNER_UID", "990")
	t.Setenv("BRIDGE_DIRECT_MEDIA_CAPABILITY_HOST", "media.example")
	cfg := loadAt(t, envSaveConfig(t, "mirror:\n  uploadHost: upload.example\n"))
	if cfg.Mirror.UploadHost != "" {
		t.Errorf("the file's upload host was taken: %q", cfg.Mirror.UploadHost)
	}
	if got := cfg.MirrorCannotRun(); !slices.Equal(got, []string{"mirror.uploadHost"}) {
		t.Errorf("the mirror cannot run = %v, want mirror.uploadHost", got)
	}
}
