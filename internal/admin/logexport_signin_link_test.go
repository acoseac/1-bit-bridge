package admin

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// signInLine is the line the handler kind writes for the sign-in link the
// built-in Tailscale node prints while it waits, as internal/tsnet logs it.
func signInLine(t *testing.T, kind, link string) string {
	t.Helper()
	var b bytes.Buffer
	r := slog.NewRecord(time.Now().Add(-time.Minute), slog.LevelInfo,
		"To start this tsnet server, restart with TS_AUTHKEY set, or go to: "+link, 0)
	r.AddAttrs(slog.String("source", "tsnet.user"))
	if err := dacLineHandlers[kind](&b).Handle(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// TestTheRedactedDownloadsLoseTheSignInLink: whoever opens a sign-in link can
// add this bridge's node to a tailnet of their own, and a bug report is made to
// be pasted in public (backlog B1982). The bundle and the redacted export put
// fixed words in the link's place, in a text line and in a JSON one. The plain
// download keeps it: that is where Settings sends the owner.
func TestTheRedactedDownloadsLoseTheSignInLink(t *testing.T) {
	const link = "https://login.tailscale.com/a/0123456789abcdef"
	const export = "/api/logs/export?level=all&since=all"
	for kind := range dacLineHandlers {
		t.Run(kind, func(t *testing.T) {
			written := signInLine(t, kind, link)
			redacted := strings.Replace(written, link, "<sign-in link>", 1)
			if redacted == written {
				t.Fatalf("the %s handler wrote %q, want the link whole in it", kind, written)
			}
			if kind == "json" && !json.Valid([]byte(redacted)) {
				t.Errorf("the redacted line is no longer JSON: %s", redacted)
			}
			s := logTestServer(t, written+"\n")
			for _, c := range []struct{ path, want string }{
				{export, written},
				{export + "&redact=false", written},
				{export + "&redact=true", redacted},
				{"/api/logs/bundle", redacted},
				{"/api/logs/bundle?redact=false", redacted},
			} {
				rec := doGet(t, s, c.path)
				if got := dacLogLines(rec.Body.String()); rec.Code != http.StatusOK || len(got) != 1 || got[0] != c.want {
					t.Errorf("%s answers %d with\n%s\nwant 200 with\n%s", c.path, rec.Code, strings.Join(got, "\n"), c.want)
				}
			}
		})
	}
}

// TestTheSignInLinkRuleTakesTheLinkAlone: the rule reads an address under
// Tailscale's login host to white space, a quote or an escape, and takes no
// other host's.
func TestTheSignInLinkRuleTakesTheLinkAlone(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`go to: https://login.tailscale.com/a/0123`, `go to: <sign-in link>`},
		{`go to https://login.tailscale.com/a/0123 now`, `go to <sign-in link> now`},
		{`msg="go to: https://login.tailscale.com/a/0123" source=tsnet.user`, `msg="go to: <sign-in link>" source=tsnet.user`},
		{`msg="said \"https://login.tailscale.com/a/0123\"" n=1`, `msg="said \"<sign-in link>\"" n=1`},
		{`link=https://login.tailscale.com/a/0123?refresh=1 n=1`, `link=<sign-in link> n=1`},
		{`go to https://login.tailscale.com.example.com/a/0123`, `go to https://login.tailscale.com.example.com/a/0123`},
		{`see https://tailscale.com/kb/1282`, `see https://tailscale.com/kb/1282`},
	} {
		if got := redactLogLine(tc.in); got != tc.want {
			t.Errorf("redactLogLine(%q)\n= %q\nwant %q", tc.in, got, tc.want)
		}
	}
}
