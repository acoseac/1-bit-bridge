package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/acoseac/1-bit-bridge/internal/auth"
)

// uploadTokensIn is the store of the tokens under dataDir that can add music
// and do nothing else. It opens nothing yet, the paired devices' tokens.json
// least of all: a damaged one stops nobody who makes, lists or revokes these.
func uploadTokensIn(dataDir string) *auth.UploadStore {
	return auth.NewUploadStore(filepath.Join(dataDir, uploadTokensFileName))
}

// grantFlag is every --grant one call gives, an empty one included, which is
// what a script's unset variable makes of it. A plain string flag keeps the last
// one alone, so the first grant's token would stand while the command exits 0.
type grantFlag []string

func (g *grantFlag) String() string     { return strings.Join(*g, ", ") }
func (g *grantFlag) Set(v string) error { *g = append(*g, v); return nil }

// refuseSecondGrant says whether a call of cmd gives more than one --grant, the
// same word twice included.
func refuseSecondGrant(cmd string, grants grantFlag, stderr io.Writer) bool {
	if len(grants) < 2 {
		return false
	}
	fmt.Fprintf(stderr, "%s: one grant for each call, and --grant is given %d times\n", cmd, len(grants))
	return true
}

// refuseBadGrant says whether grant, as a --grant given to cmd holds it, is a
// word no upload token can go by, an empty one included.
func refuseBadGrant(cmd, grant string, stderr io.Writer) bool {
	if auth.ValidGrant(grant) {
		return false
	}
	fmt.Fprintf(stderr, "%s: --grant %q is not 1 to 64 characters of A-Z a-z 0-9 _ -\n", cmd, grant)
	return true
}

// refuseUploadToken says whether id is spelled as an upload token's, which cmd
// does not work on. Asked before any config is read, so the answer is the same
// for a token that is there and one that is not.
func refuseUploadToken(cmd, id string, stderr io.Writer) bool {
	if !auth.IsUploadID(id) {
		return false
	}
	fmt.Fprintf(stderr, "%s: a token that can only add music, whose ID begins with up_, can only be revoked: bridge token revoke <id>\n", cmd)
	return true
}

// pairUploadOnly is `bridge pair --upload-only`: it makes a token for grant,
// in place of the one the grant has, and prints it as one line of JSON for the
// script that asked. Nothing else goes to stdout.
func pairUploadOnly(configPath, grant, name string, stdout, stderr io.Writer) int {
	dataDir, exit := tokenDataDir(configPath, "pair", stderr)
	if exit != 0 {
		return exit
	}
	raw, tok, err := uploadTokensIn(dataDir).Make(grant, name)
	if err != nil {
		fmt.Fprintf(stderr, "pair: %v\n", err)
		return 1
	}
	if err := json.NewEncoder(stdout).Encode(struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}{tok.ID, raw}); err != nil {
		fmt.Fprintf(stderr, "pair: the token was made, but it could not be printed: %v\n"+
			"It is kept nowhere: run the same command again, which puts a new token in its place.\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "Made a token for grant %s (%s). It can add music and do nothing else.\n"+
		"It won't be shown again. A token the grant had before is revoked.\n", tok.Grant, tok.Name)
	return 0
}

// revokeUploadToken is `bridge token revoke` for an upload token, named by its
// id or, where id is "", by its grant. A grant with no token is a success:
// whoever revokes by the grant runs the command again after a crash.
func revokeUploadToken(configPath, id, grant string, stdout, stderr io.Writer) int {
	dataDir, exit := tokenDataDir(configPath, "token revoke", stderr)
	if exit != 0 {
		return exit
	}
	store, revoked := uploadTokensIn(dataDir), "Token "+id+" revoked."
	revoke := func() error { return store.Revoke(id) }
	if id == "" {
		revoked = "The token of grant " + grant + " is revoked."
		revoke = func() error { return store.RevokeGrant(grant) }
	}
	err := revoke()
	if id == "" && errors.Is(err, auth.ErrNotFound) {
		fmt.Fprintf(stdout, "Grant %s has no token.\n", grant)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "revoke: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, revoked, "Nothing can add music with it any more.")
	return 0
}
