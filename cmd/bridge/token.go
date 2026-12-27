package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// tokenCmd dispatches the `bridge token <subcommand>` family. Kept
// nested under one CLI verb so the surface stays organised — these
// are operator-facing lifecycle commands that pair naturally with
// each other (list / rotate / expire / revoke).
//
// `bridge pair` already exists at the top level for minting; rather
// than duplicating that logic under `bridge token mint`, the
// existing `pair` command stays where it is and `token` is the
// post-mint operations namespace.
func tokenCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		tokenUsage(stderr)
		return 2
	}
	switch args[0] {
	case "list":
		return tokenListCmd(args[1:], stdout, stderr)
	case "rotate":
		return tokenRotateCmd(args[1:], stdout, stderr)
	case "expire":
		return tokenExpireCmd(args[1:], stdout, stderr)
	case "revoke":
		return tokenRevokeCmd(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		tokenUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown token subcommand: %s\n\n", args[0])
		tokenUsage(stderr)
		return 2
	}
}

func tokenUsage(w io.Writer) {
	fmt.Fprint(w, `bridge token <subcommand>

Subcommands:
  list      Print all paired tokens with their lifecycle state.
  rotate    Replace the raw bytes of an existing token (preserves ID).
  expire    Set or clear the ExpiresAt cutoff for a token.
  revoke    Permanently delete a token.

Run "bridge token <subcommand> -h" for subcommand-specific flags.
`)
}

// openTokenStoreFromCfg is the shared config-load + token-store-open
// tail used by every `bridge token <subcommand>` after each subcommand's
// own flag.Parse runs. Each token subcommand has its own flag shape
// (rotate / revoke take a positional id, expire adds --in / --clear),
// so the FlagSet itself can't be shared — only the load+open pair can.
// Returns (store, exitCode); exitCode != 0 means the caller should
// return exitCode immediately and `store` is nil. Extracted to
// eliminate the four-way duplicate the SonarCloud per-PR duplication
// gate flagged.
//
// writer names the subcommand when it writes the token store (rotate,
// expire, revoke), which then asks the record of the data dir first
// (refuseDataDirAway, backlog B727): a write would make the data dir and its
// tokens.json where its volume is not mounted. "" for list, a read.
func openTokenStoreFromCfg(configPath, writer string, stderr io.Writer) (*auth.Store, int) {
	// loadCLIConfig, not config.Load: the flag's default is the EMPTY
	// string, so config.Load received "" and every `bridge token`
	// subcommand died with `read config "": open : no such file or
	// directory` unless the operator passed --config explicitly — on a
	// host with a perfectly good platform install, and while the flag's
	// own help text promised the ./bridge.yaml-then-platform fallback
	// that only loadCLIConfig implements. `bridge token revoke` is the
	// documented recovery path for an orphaned token, so this was the
	// one command an operator reaches for when something is already
	// wrong.
	cfg, cfgPath, err := loadCLIConfig(configPath)
	if err != nil {
		fmt.Fprintf(stderr, configLoadFailedFormat, err)
		return nil, 2
	}
	if writer != "" && refuseDataDirAway(writer, cfgPath, cfg.DataDir, stderr) {
		return nil, 1
	}
	store, err := auth.OpenStore(filepath.Join(cfg.DataDir, tokensFileName))
	if err != nil {
		fmt.Fprintf(stderr, openTokenStoreFailedFormat, err)
		return nil, 1
	}
	return store, 0
}

func tokenListCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("token list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	store, exit := openTokenStoreFromCfg(*configPath, "", stderr)
	if exit != 0 {
		return exit
	}
	tokens := store.List()
	if len(tokens) == 0 {
		fmt.Fprintln(stdout, "No paired tokens. Run `bridge pair --name <device>` to mint one.")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tCREATED\tLAST USED\tROTATED\tEXPIRES")
	for _, t := range tokens {
		lastUsed := "never"
		if !t.LastUsedAt.IsZero() {
			lastUsed = t.LastUsedAt.UTC().Format(time.RFC3339)
		}
		rotated := "—"
		if !t.RotatedAt.IsZero() {
			rotated = t.RotatedAt.UTC().Format(time.RFC3339)
		}
		expires := "never"
		if t.ExpiresAt != nil && !t.ExpiresAt.IsZero() {
			expires = t.ExpiresAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			t.ID,
			t.Name,
			t.CreatedAt.UTC().Format(time.RFC3339),
			lastUsed,
			rotated,
			expires,
		)
	}
	_ = tw.Flush()
	return 0
}

func tokenRotateCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("token rotate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseSecondArgument(fs, "token rotate", "token ID", stderr) {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(stderr, "rotate: missing token ID argument")
		fmt.Fprintln(stderr, "Usage: bridge token rotate [--config X] <id>")
		return 2
	}
	id := fs.Arg(0)
	store, exit := openTokenStoreFromCfg(*configPath, "token rotate", stderr)
	if exit != 0 {
		return exit
	}
	raw, tok, err := store.Rotate(id)
	if err != nil {
		fmt.Fprintf(stderr, "rotate: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, "Token rotated. The previous raw token is now invalid.")
	fmt.Fprintf(stdout, "  Device: %s\n", tok.Name)
	fmt.Fprintf(stdout, "  ID:     %s\n", tok.ID)
	fmt.Fprintf(stdout, "\nNew bearer token (paste into the 1-bit Bridge Editor; it won't be shown again):\n")
	fmt.Fprintf(stdout, "  %s\n", raw)
	fmt.Fprintln(stdout, "\nFor a re-pair QR, open the admin console and click 'Rotate' on this token.")
	return 0
}

func tokenExpireCmd(args []string, stdout, stderr io.Writer) int {
	return tokenExpire(args, stdout, stderr, (*auth.Store).SetExpiry)
}

// tokenExpire is tokenExpireCmd over setExpiry, the token store's SetExpiry in
// production, so a test can hand it an answer the store does not give yet
// (B1041).
func tokenExpire(args []string, stdout, stderr io.Writer,
	setExpiry func(s *auth.Store, id string, exp *time.Time) (auth.Token, error)) int {
	fs := flag.NewFlagSet("token expire", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	in := fs.Duration("in", 0, "invalidate the token after this duration from now (e.g. 24h, 7*24h). Required unless --clear is set.")
	clear := fs.Bool("clear", false, "remove an existing expiry from the token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseSecondArgument(fs, "token expire", "token ID", stderr) {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(stderr, "expire: missing token ID argument")
		fmt.Fprintln(stderr, "Usage: bridge token expire [--config X] (--in <duration> | --clear) <id>")
		return 2
	}
	if *in == 0 && !*clear {
		fmt.Fprintln(stderr, "expire: must specify either --in <duration> or --clear")
		return 2
	}
	if *in != 0 && *clear {
		fmt.Fprintln(stderr, "expire: --in and --clear are mutually exclusive")
		return 2
	}
	id := fs.Arg(0)
	store, exit := openTokenStoreFromCfg(*configPath, "token expire", stderr)
	if exit != 0 {
		return exit
	}
	var exp *time.Time
	if !*clear {
		t := time.Now().Add(*in).UTC()
		exp = &t
	}
	tok, err := setExpiry(store, id, exp)
	if errors.Is(err, auth.ErrSenderQualificationRequired) {
		fmt.Fprintf(stderr, "expire: token %s: current bearer requires sender qualification\n", id)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "expire: %v\n", err)
		return 1
	}
	if exp == nil {
		fmt.Fprintf(stdout, "Cleared expiry on token %s (%s).\n", tok.ID, tok.Name)
	} else {
		fmt.Fprintf(stdout, "Token %s (%s) will expire at %s (UTC).\n",
			tok.ID, tok.Name, tok.ExpiresAt.Format(time.RFC3339))
	}
	return 0
}

func tokenRevokeCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("token revoke", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", configFlagUsage)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if refuseSecondArgument(fs, "token revoke", "token ID", stderr) {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprintln(stderr, "revoke: missing token ID argument")
		fmt.Fprintln(stderr, "Usage: bridge token revoke [--config X] <id>")
		return 2
	}
	id := fs.Arg(0)
	store, exit := openTokenStoreFromCfg(*configPath, "token revoke", stderr)
	if exit != 0 {
		return exit
	}
	if err := store.Revoke(id); err != nil {
		fmt.Fprintf(stderr, "revoke: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Token %s revoked. The device will need a fresh pair to reconnect.\n", id)
	return 0
}
