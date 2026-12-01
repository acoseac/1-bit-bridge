package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

// The copy route's verbs (backlog B1), what the control plane runs as the
// tenant's user.

// seedCopy opens the data dir's store and publishes the copy files names,
// each file's object of the digest of its letter: the first file of a letter
// commits it and the others deduplicate to it, as a home bridge's do.
func seedCopy(t *testing.T, cfgPath string, bridge string, files map[string]byte) {
	t.Helper()
	store, err := manifest.OpenStore(manifest.DefaultDBPath(filepath.Join(filepath.Dir(cfgPath), "data")))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for path, c := range files {
		sha := strings.Repeat(string(c), 64)
		p := manifest.MirrorPlacement{Root: "Music", Path: path, Version: "v1"}
		if deduped, _, err := store.MirrorDedupe(context.Background(), nil, bridge, p, 100, sha); err != nil {
			t.Fatal(err)
		} else if deduped {
			continue
		}
		r := manifest.MirrorPublication{BridgeID: bridge, ObjectID: "o" + string(c), Generation: 1, Placement: p, Size: 100, SHA256: sha}
		if err := store.MirrorRecord(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		if _, err := store.MirrorPublish(context.Background(), nil, bridge, r.ObjectID, p, 100, sha); err != nil {
			t.Fatal(err)
		}
	}
}

func decodeCLI(t *testing.T, stdout string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(stdout), v); err != nil {
		t.Fatalf("the answer %q is not one JSON document: %v", stdout, err)
	}
}

// TestTheMirrorVerbsDropListAndAcknowledge: a drop prints the objects no
// file points at any more; pending-deletions lists them again until the
// deletion helper acknowledges each, idempotently, a live object refused;
// usage counts each object once.
func TestTheMirrorVerbsDropListAndAcknowledge(t *testing.T) {
	cfgPath := writeValidConfig(t)
	seedCopy(t, cfgPath, "home", map[string]byte{"A/1.flac": 'a', "A/2.flac": 'b', "B/1.flac": 'a'})
	seedCopy(t, cfgPath, "homes", map[string]byte{"A/1.flac": 'c'})
	var usage struct {
		VerifiedBytes int64 `json:"verifiedBytes"`
		Bridges       []struct {
			BridgeID      string `json:"bridgeId"`
			VerifiedBytes int64  `json:"verifiedBytes"`
			Objects       int64  `json:"objects"`
			Files         int64  `json:"files"`
		} `json:"bridges"`
	}
	stdout, stderr, code := runCapture(t, "mirror", "usage", "--json", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("usage: %d %s", code, stderr)
	}
	decodeCLI(t, stdout, &usage)
	if usage.VerifiedBytes != 300 || len(usage.Bridges) != 2 || usage.Bridges[0].BridgeID != "home" ||
		usage.Bridges[0].VerifiedBytes != 200 || usage.Bridges[0].Objects != 2 || usage.Bridges[0].Files != 3 {
		t.Fatalf("usage = %+v", usage)
	}
	var drop struct {
		Dropped          int64    `json:"dropped"`
		PendingDeletions []string `json:"pendingDeletions"`
	}
	stdout, stderr, code = runCapture(t, "mirror", "drop", "--bridge", "home", "--root", "Music", "--path", "A", "--json", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("drop: %d %s", code, stderr)
	}
	decodeCLI(t, stdout, &drop)
	if drop.Dropped != 2 || strings.Join(drop.PendingDeletions, ",") != "home/ob" {
		t.Fatalf("drop = %+v, want two files and home/ob (oa still serves B)", drop)
	}
	stdout, _, code = runCapture(t, "mirror", "drop", "--bridge", "home", "--root", "Music", "--path", "A", "--config", cfgPath)
	if code != 0 || stdout != "" {
		t.Fatalf("the drop again: %d %q, want nothing", code, stdout)
	}
	for i := 0; i < 2; i++ {
		stdout, _, code = runCapture(t, "mirror", "pending-deletions", "--config", cfgPath)
		if code != 0 || stdout != "home/ob\n" {
			t.Fatalf("pending-deletions, listing %d: %d %q", i+1, code, stdout)
		}
	}
	var pending struct {
		PendingDeletions []struct {
			Key, BridgeID, ObjectID string
			Size                    int64
		} `json:"pendingDeletions"`
	}
	stdout, _, _ = runCapture(t, "mirror", "pending-deletions", "--json", "--config", cfgPath)
	decodeCLI(t, stdout, &pending)
	if len(pending.PendingDeletions) != 1 || pending.PendingDeletions[0].Key != "home/ob" || pending.PendingDeletions[0].Size != 100 {
		t.Fatalf("pending-deletions --json = %+v", pending)
	}
	_, stderr, code = runCapture(t, "mirror", "deleted", "home/ob", "home/oa", "--config", cfgPath)
	if code != 2 {
		t.Fatalf("flags after the arguments: %d %s, want 2 (flag.Parse stops at the first argument)", code, stderr)
	}
	stdout, stderr, code = runCapture(t, "mirror", "deleted", "--config", cfgPath, "home/ob", "home/oa")
	if code != 1 || !strings.Contains(stdout, "acknowledged 1 object(s)") || !strings.Contains(stderr, "home/oa is no object pending deletion") {
		t.Fatalf("deleted, a live object among them: %d %q %q", code, stdout, stderr)
	}
	stdout, _, code = runCapture(t, "mirror", "deleted", "--config", cfgPath, "home/ob")
	if code != 0 || !strings.Contains(stdout, "acknowledged 0 object(s)") {
		t.Fatalf("deleted again: %d %q", code, stdout)
	}
	if stdout, _, _ = runCapture(t, "mirror", "pending-deletions", "--config", cfgPath); stdout != "" {
		t.Fatalf("pending after the acknowledgement: %q", stdout)
	}
	stdout, _, code = runCapture(t, "mirror", "drop", "--bridge", "home", "--all", "--config", cfgPath)
	if code != 0 || stdout != "home/oa\n" {
		t.Fatalf("drop --all: %d %q", code, stdout)
	}
	if stdout, _, _ = runCapture(t, "mirror", "usage", "--bridge", "homes", "--config", cfgPath); !strings.HasPrefix(stdout, "homes  verified 100 bytes in 1 object(s), 1 file(s)") {
		t.Fatalf("homes' usage after home's drops: %q", stdout)
	}
}

// TestTheMirrorVerbsRefuseWhatTheyCannotName: exit 2, nothing opened.
func TestTheMirrorVerbsRefuseWhatTheyCannotName(t *testing.T) {
	cfgPath := writeValidConfig(t)
	for _, args := range [][]string{
		{"mirror"},
		{"mirror", "nonsense"},
		{"mirror", "drop", "--bridge", "home"},
		{"mirror", "drop", "--bridge", "home", "--all", "--root", "Music"},
		{"mirror", "drop", "--bridge", "home", "--path", "A"},
		{"mirror", "drop", "--bridge", "home", "--root", "Music", "--path", ""},
		{"mirror", "drop", "--bridge", "a/b", "--all"},
		{"mirror", "drop", "--bridge", "home", "--all", "extra"},
		{"mirror", "deleted"},
		{"mirror", "deleted", "home"},
		{"mirror", "deleted", "home/o/1"},
		{"mirror", "usage", "--bridge", "a.b"},
		{"token", "revoke-scope", "full", "--bridge", "home"},
		{"token", "revoke-scope", "sync"},
	} {
		if _, stderr, code := runCapture(t, append(args, "--config", cfgPath)...); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfgPath), "data")); !os.IsNotExist(err) {
		t.Fatalf("a refused verb made the data dir: %v", err)
	}
}

// base64urlToken is a raw token's or a code's shape.
var base64urlToken = regexp.MustCompile(`[A-Za-z0-9_-]{43}`)

// TestPairScopeSyncPrintsACodeAndNoToken: the sync token is minted in its
// own store, tokens.json untouched, and the one 43-character secret printed
// is the code, which redeems once for that token; every misuse of the flags
// is exit 2.
func TestPairScopeSyncPrintsACodeAndNoToken(t *testing.T) {
	cfgPath := writeValidConfig(t)
	dataDir := filepath.Join(filepath.Dir(cfgPath), "data")
	stdout, stderr, code := runCapture(t, "pair", "--scope", "sync", "--bridge-id", "home", "--code-only", "--json", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("pair --scope sync: %d %s", code, stderr)
	}
	var out struct {
		Code, TokenID, BridgeID, ExpiresAt string
	}
	decodeCLI(t, stdout, &out)
	if out.BridgeID != "home" || out.TokenID == "" || !auth.ValidSyncCodeShape(out.Code) || out.ExpiresAt == "" {
		t.Fatalf("the answer = %+v", out)
	}
	if secrets := base64urlToken.FindAllString(stdout, -1); len(secrets) != 1 || secrets[0] != out.Code {
		t.Fatalf("the answer prints %d secret(s), want the code alone: %q", len(secrets), stdout)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "tokens.json")); !os.IsNotExist(err) {
		t.Fatalf("a sync pairing wrote tokens.json: %v", err)
	}
	tokens := auth.OpenSyncStore(filepath.Join(dataDir, auth.SyncTokensFileName)).List()
	if len(tokens) != 1 || tokens[0].ID != out.TokenID || tokens[0].BridgeID != "home" {
		t.Fatalf("the sync store holds %+v", tokens)
	}
	taken, err := auth.NewSyncCodes(dataDir).Take(out.Code)
	if err != nil || taken.TokenID != out.TokenID || taken.TokenHash != tokens[0].Hash {
		t.Fatalf("the code: %+v, %v", taken, err)
	}
	stdout, _, code = runCapture(t, "pair", "--scope", "sync", "--bridge-id", "home", "--code-only", "--config", cfgPath)
	if code != 0 || !strings.Contains(stdout, "Sync code for bridge home") {
		t.Fatalf("the human answer: %d %q", code, stdout)
	}
	for _, args := range [][]string{
		{"pair", "--scope", "sync", "--bridge-id", "home"},
		{"pair", "--scope", "sync", "--bridge-id", "home", "--code-only", "--name", "x"},
		{"pair", "--scope", "sync", "--bridge-id", "a.b", "--code-only"},
		{"pair", "--scope", "sync", "--code-only"},
		{"pair", "--scope", "everything", "--name", "x"},
		{"pair", "--name", "x", "--code-only"},
		{"pair", "--name", "x", "--json"},
	} {
		if _, stderr, code := runCapture(t, append(args, "--config", cfgPath)...); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, stderr)
		}
	}
	var revoked struct {
		BridgeID string `json:"bridgeId"`
		Revoked  int    `json:"revoked"`
	}
	stdout, stderr, code = runCapture(t, "tokens", "revoke-scope", "sync", "--bridge", "home", "--json", "--config", cfgPath)
	if code != 0 {
		t.Fatalf("revoke-scope: %d %s", code, stderr)
	}
	decodeCLI(t, stdout, &revoked)
	if revoked.BridgeID != "home" || revoked.Revoked != 2 {
		t.Fatalf("revoke-scope = %+v, want both of home's tokens", revoked)
	}
	if stdout, _, code = runCapture(t, "token", "revoke-scope", "sync", "--bridge", "home", "--config", cfgPath); code != 0 || !strings.Contains(stdout, "Revoked 0 sync token(s)") {
		t.Fatalf("revoke-scope again: %d %q", code, stdout)
	}
}
