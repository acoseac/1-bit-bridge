package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/manifest"
	"github.com/acoseac/1-bit-bridge/internal/mirror"
)

// The copy route's verbs (backlog B1): what the control plane runs on a
// tenant bridge, as the tenant's user, each with --json for its reader: the
// sync code a home bridge redeems (`bridge pair --scope sync`), the drop of
// a copy's files and the objects their drop leaves no file of, listed again
// until the deletion helper acknowledges each (the helper deletes them,
// never this bridge), the usage the lapse check reads, and the revocation of
// a bridge's sync tokens. Each asks the record of the data dir first
// (refuseDataDirAway): a store opened where the volume is away would be a
// fresh one.

// pairSyncCmd mints a sync token for bridgeID and a one-time code bound to
// it, and prints the code alone: the token's secret is rotated when the
// home bridge redeems the code (POST /v1/mirror/redeem), so it exists only
// there, and the control plane never holds a sync token.
func pairSyncCmd(configPath, bridgeID string, asJSON bool, stdout, stderr io.Writer) int {
	cfg, cfgPath, err := loadCLIConfig(configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		return 2
	}
	if refuseDataDirAway("pair", cfgPath, cfg.DataDir, stderr) {
		return 1
	}
	tokens := auth.OpenSyncStore(filepath.Join(cfg.DataDir, auth.SyncTokensFileName))
	_, tok, err := tokens.Mint(bridgeID)
	if err != nil {
		fmt.Fprintf(stderr, "pair: mint the sync token: %v\n", err)
		return 1
	}
	code, expires, err := auth.NewSyncCodes(cfg.DataDir).Issue(tok)
	if err != nil {
		// A token no code redeems is of no use to anyone: its secret was
		// printed nowhere.
		if rerr := tokens.Revoke(tok.ID); rerr != nil {
			fmt.Fprintf(stderr, "pair: revoke the sync token %s left without a code: %v\n", tok.ID, rerr)
		}
		fmt.Fprintf(stderr, "pair: issue the sync code: %v\n", err)
		return 1
	}
	if asJSON {
		return writeCLIJSON(stdout, stderr, struct {
			Code      string    `json:"code"`
			TokenID   string    `json:"tokenId"`
			BridgeID  string    `json:"bridgeId"`
			ExpiresAt time.Time `json:"expiresAt"`
		}{code, tok.ID, tok.BridgeID, expires})
	}
	fmt.Fprintf(stdout, "Sync code for bridge %s (it redeems once, until %s UTC):\n  %s\n",
		tok.BridgeID, expires.Format(time.RFC3339), code)
	return 0
}

// writeCLIJSON prints v as one JSON document on stdout.
func writeCLIJSON(stdout, stderr io.Writer, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(stderr, "encode the answer: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "%s\n", b)
	return 0
}

func mirrorUsage(w io.Writer) {
	fmt.Fprint(w, `bridge mirror <subcommand>

A tenant bridge's copy of a home bridge (the copy route). Each takes
--config and --json.

Subcommands:
  drop --bridge <id> (--all | --root <R> [--path <P>])
                     Drop copied files (a path drops what lies below it too) and
                     print each object no file points at any more, as
                     <bridge>/<object id>: pending deletion until acknowledged.
  pending-deletions  Print every object pending deletion, again until each is
                     acknowledged.
  deleted <bridge>/<object id>...
                     Acknowledge objects the deletion helper deleted
                     (idempotent; a live object is refused).
  usage [--bridge <id>]
                     Print each bridge's verified bytes, each object once.
`)
}

// mirrorCmd dispatches `bridge mirror <subcommand>`.
func mirrorCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		mirrorUsage(stderr)
		return 2
	}
	switch args[0] {
	case "drop":
		return mirrorDropCmd(ctx, args[1:], stdout, stderr)
	case "pending-deletions":
		return mirrorPendingCmd(ctx, args[1:], stdout, stderr)
	case "deleted":
		return mirrorDeletedCmd(ctx, args[1:], stdout, stderr)
	case "usage":
		return mirrorUsageCmd(ctx, args[1:], stdout, stderr)
	case "-h", "--help", "help":
		mirrorUsage(stdout)
		return 0
	}
	fmt.Fprintf(stderr, "unknown mirror subcommand: %s\n\n", args[0])
	mirrorUsage(stderr)
	return 2
}

// openMirrorStore loads the config, asks the record of the data dir for
// name, and opens the store; exit is non-zero, said, where it cannot.
func openMirrorStore(configPath, name string, stderr io.Writer) (*manifest.Store, int) {
	cfg, cfgPath, err := loadCLIConfig(configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		return nil, 2
	}
	if refuseDataDirAway(name, cfgPath, cfg.DataDir, stderr) {
		return nil, 1
	}
	store, err := manifest.OpenStore(manifest.DefaultDBPath(cfg.DataDir))
	if err != nil {
		fmt.Fprintf(stderr, "open manifest store: %v\n", err)
		return nil, 1
	}
	return store, 0
}

// objectKey is an object's printed name: <bridge>/<object id>.
func objectKey(k manifest.MirrorObjectKey) string { return k.BridgeID + "/" + k.ObjectID }

func mirrorDropCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mirror drop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	bridge := fs.String("bridge", "", "the home bridge whose copy is dropped")
	root := fs.String("root", "", "drop the files of this root")
	path := fs.String("path", "", "with --root: drop this path and what lies below it")
	all := fs.Bool("all", false, "drop every file of the bridge's copy")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case fs.NArg() > 0:
		fmt.Fprintln(stderr, "mirror drop: takes no arguments; name the files with --root and --path, or --all")
		return 2
	case !mirror.ValidBridgeID(*bridge):
		fmt.Fprintln(stderr, "mirror drop: --bridge is 1 to 64 letters, digits, '_' or '-'")
		return 2
	case *all == set["root"]:
		fmt.Fprintln(stderr, "mirror drop: name exactly one of --all and --root")
		return 2
	case set["path"] && (!set["root"] || *path == ""):
		fmt.Fprintln(stderr, "mirror drop: --path is a path of the --root named, never empty")
		return 2
	}
	store, exit := openMirrorStore(*configPath, "mirror drop", stderr)
	if exit != 0 {
		return exit
	}
	defer store.Close()
	dropped, marked, err := store.MirrorDrop(ctx, manifest.MirrorDropScope{BridgeID: *bridge, All: *all, Root: *root, Path: *path})
	if err != nil {
		fmt.Fprintf(stderr, "mirror drop: %v\n", err)
		return 1
	}
	keys := make([]string, 0, len(marked))
	for _, k := range marked {
		keys = append(keys, objectKey(k))
	}
	if *asJSON {
		return writeCLIJSON(stdout, stderr, struct {
			Dropped          int64    `json:"dropped"`
			PendingDeletions []string `json:"pendingDeletions"`
		}{dropped, keys})
	}
	for _, k := range keys {
		fmt.Fprintln(stdout, k)
	}
	fmt.Fprintf(stderr, "dropped %d file(s); %d object(s) pending deletion\n", dropped, len(keys))
	return 0
}

func mirrorPendingCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mirror pending-deletions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "mirror pending-deletions: takes no arguments")
		return 2
	}
	store, exit := openMirrorStore(*configPath, "mirror pending-deletions", stderr)
	if exit != 0 {
		return exit
	}
	defer store.Close()
	objs, err := store.MirrorPendingDeletions(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "mirror pending-deletions: %v\n", err)
		return 1
	}
	if *asJSON {
		type pending struct {
			Key      string    `json:"key"`
			BridgeID string    `json:"bridgeId"`
			ObjectID string    `json:"objectId"`
			Size     int64     `json:"size"`
			Since    time.Time `json:"since"`
		}
		out := struct {
			PendingDeletions []pending `json:"pendingDeletions"`
		}{PendingDeletions: []pending{}}
		for _, o := range objs {
			k := manifest.MirrorObjectKey{BridgeID: o.BridgeID, ObjectID: o.ObjectID}
			out.PendingDeletions = append(out.PendingDeletions, pending{
				Key: objectKey(k), BridgeID: o.BridgeID, ObjectID: o.ObjectID, Size: o.Size,
				Since: time.Unix(0, o.PendingSince).UTC(),
			})
		}
		return writeCLIJSON(stdout, stderr, out)
	}
	for _, o := range objs {
		fmt.Fprintln(stdout, objectKey(manifest.MirrorObjectKey{BridgeID: o.BridgeID, ObjectID: o.ObjectID}))
	}
	return 0
}

func mirrorDeletedCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mirror deleted", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "mirror deleted: name each object the deletion helper deleted, as <bridge>/<object id>")
		return 2
	}
	keys := make([]manifest.MirrorObjectKey, 0, fs.NArg())
	for i, a := range fs.Args() {
		b, o, ok := strings.Cut(a, "/")
		if !ok || !mirror.ValidBridgeID(b) || !mirror.ValidObjectID(o) {
			fmt.Fprintf(stderr, "mirror deleted: argument %d is not <bridge>/<object id>\n", i+1)
			return 2
		}
		keys = append(keys, manifest.MirrorObjectKey{BridgeID: b, ObjectID: o})
	}
	store, exit := openMirrorStore(*configPath, "mirror deleted", stderr)
	if exit != 0 {
		return exit
	}
	defer store.Close()
	removed, live, err := store.MirrorAcknowledgeDeleted(ctx, keys)
	if err != nil {
		fmt.Fprintf(stderr, "mirror deleted: %v\n", err)
		return 1
	}
	refused := make([]string, 0, len(live))
	for _, k := range live {
		refused = append(refused, objectKey(k))
	}
	code := 0
	if len(refused) > 0 {
		code = 1
	}
	if *asJSON {
		if writeCLIJSON(stdout, stderr, struct {
			Acknowledged int64    `json:"acknowledged"`
			NotPending   []string `json:"notPending"`
		}{removed, refused}) != 0 {
			return 1
		}
		return code
	}
	fmt.Fprintf(stdout, "acknowledged %d object(s)\n", removed)
	for _, k := range refused {
		fmt.Fprintf(stderr, "mirror deleted: %s is no object pending deletion, and stays\n", k)
	}
	return code
}

func mirrorUsageCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mirror usage", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	bridge := fs.String("bridge", "", "one bridge's copy alone")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || (*bridge != "" && !mirror.ValidBridgeID(*bridge)) {
		fmt.Fprintln(stderr, "mirror usage: takes no arguments, and --bridge is 1 to 64 letters, digits, '_' or '-'")
		return 2
	}
	store, exit := openMirrorStore(*configPath, "mirror usage", stderr)
	if exit != 0 {
		return exit
	}
	defer store.Close()
	us, err := store.MirrorUsage(ctx, *bridge)
	if err != nil {
		fmt.Fprintf(stderr, "mirror usage: %v\n", err)
		return 1
	}
	if *asJSON {
		type bridgeUsage struct {
			BridgeID               string `json:"bridgeId"`
			VerifiedBytes          int64  `json:"verifiedBytes"`
			Objects                int64  `json:"objects"`
			Files                  int64  `json:"files"`
			PendingDeletionBytes   int64  `json:"pendingDeletionBytes"`
			PendingDeletionObjects int64  `json:"pendingDeletionObjects"`
		}
		out := struct {
			VerifiedBytes int64         `json:"verifiedBytes"`
			Bridges       []bridgeUsage `json:"bridges"`
		}{Bridges: []bridgeUsage{}}
		for _, u := range us {
			out.VerifiedBytes += u.VerifiedBytes
			out.Bridges = append(out.Bridges, bridgeUsage{u.BridgeID, u.VerifiedBytes, u.Objects, u.Files, u.PendingBytes, u.PendingObjects})
		}
		return writeCLIJSON(stdout, stderr, out)
	}
	for _, u := range us {
		fmt.Fprintf(stdout, "%s  verified %d bytes in %d object(s), %d file(s); pending deletion %d bytes in %d object(s)\n",
			u.BridgeID, u.VerifiedBytes, u.Objects, u.Files, u.PendingBytes, u.PendingObjects)
	}
	return 0
}

// tokenRevokeScopeCmd is `bridge token revoke-scope sync --bridge <id>`: an
// unlink, every sync token of the bridge ended. Full tokens are not scoped,
// and are revoked one at a time (`bridge token revoke`).
func tokenRevokeScopeCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || args[0] != "sync" {
		fmt.Fprintln(stderr, "revoke-scope: the one scope it revokes is sync")
		fmt.Fprintln(stderr, "Usage: bridge token revoke-scope sync --bridge <id> [--config X] [--json]")
		return 2
	}
	fs := flag.NewFlagSet("token revoke-scope", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	bridge := fs.String("bridge", "", "the home bridge whose sync tokens are ended")
	asJSON := fs.Bool("json", false, "print the answer as JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 || !mirror.ValidBridgeID(*bridge) {
		fmt.Fprintln(stderr, "revoke-scope: --bridge is 1 to 64 letters, digits, '_' or '-', and nothing follows it")
		return 2
	}
	cfg, cfgPath, err := loadCLIConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		return 2
	}
	if refuseDataDirAway("token revoke-scope", cfgPath, cfg.DataDir, stderr) {
		return 1
	}
	n, err := auth.OpenSyncStore(filepath.Join(cfg.DataDir, auth.SyncTokensFileName)).RevokeBridge(*bridge)
	if err != nil {
		fmt.Fprintf(stderr, "revoke-scope: %v\n", err)
		return 1
	}
	if *asJSON {
		return writeCLIJSON(stdout, stderr, struct {
			BridgeID string `json:"bridgeId"`
			Revoked  int    `json:"revoked"`
		}{*bridge, n})
	}
	fmt.Fprintf(stdout, "Revoked %d sync token(s) of bridge %s.\n", n, *bridge)
	return 0
}
