package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"syscall"
	"testing"
	"time"

	servertls "github.com/acoseac/1-bit-bridge/internal/tls"
)

// B1830: the redaction finds an IPv6 address wherever a line or the bundle's
// prose holds one, and leaves what only looks like one.

// requireRedactedAs holds the redaction of the line each handler writes for
// written to the line the same handler writes for left, so what stands around
// an address stays byte for byte and a JSON line is JSON still.
func requireRedactedAs(t *testing.T, written, left []slog.Attr) {
	t.Helper()
	at := time.Now()
	for kind := range dacLineHandlers {
		got := redactLogLine(logLine(t, kind, at, slog.LevelWarn, written...))
		if want := logLine(t, kind, at, slog.LevelWarn, left...); got != want {
			t.Errorf("%s: the redaction gives\n%s\nwant\n%s", kind, got, want)
		}
		if kind == "json" && !json.Valid([]byte(got)) {
			t.Errorf("the redaction breaks the line's JSON:\n%s", got)
		}
	}
}

// TestTheRedactionHidesTheAddressesTheBridgeLogs: the attributes of the lines
// the bridge writes an address in without brackets, or a list of them.
func TestTheRedactionHidesTheAddressesTheBridgeLogs(t *testing.T) {
	const hint = "a rotation would advertise it: bridge cert rotate, a restart, and a re-pair of every paired device"
	for _, tc := range []struct {
		name          string
		written, left []slog.Attr
	}{
		{"an address held back (internal/api)",
			[]slog.Attr{slog.String("addr", "2001:db8::2"), slog.String("hint", hint)},
			[]slog.Attr{slog.String("addr", "<ip>"), slog.String("hint", hint)}},
		{"a failed login",
			[]slog.Attr{slog.String("ip", "2001:db8:0:1::c0a8"), slog.String("username", "admin"), slog.Any("err", syscall.EINVAL)},
			[]slog.Attr{slog.String("ip", "<ip>"), slog.String("username", "admin"), slog.Any("err", syscall.EINVAL)}},
		{"two addresses re-advertised (internal/mdns)",
			[]slog.Attr{slog.String("iface", "en0"), slog.Any("ips", []string{"fe80::1c2b:3aff:fe4d:5e6f", "fd22::2"})},
			[]slog.Attr{slog.String("iface", "en0"), slog.Any("ips", []string{"<ip>", "<ip>"})}},
		{"three, one of them IPv4",
			[]slog.Attr{slog.String("iface", "en0"), slog.Any("ips", []string{"192.0.2.7", "fd22::2", "2001:db8::2"})},
			[]slog.Attr{slog.String("iface", "en0"), slog.Any("ips", []string{"<ip>", "<ip>", "<ip>"})}},
	} {
		t.Run(tc.name, func(t *testing.T) { requireRedactedAs(t, tc.written, tc.left) })
	}
}

// TestTheRedactionHidesAnIPv6AddressWhereverItStands: in each form an address
// is written in, the punctuation around it kept; the loopback and unspecified
// addresses stay, an IPv4-mapped one too.
func TestTheRedactionHidesAnIPv6AddressWhereverItStands(t *testing.T) {
	for _, tc := range []struct{ name, written, left string }{
		{"bare", "fd22::2", "<ip>"},
		{"in full", "2001:db8:1:2:3:4:5:6", "<ip>"},
		{"in brackets with a port", "dial tcp [fd22::2]:7788", "dial tcp <ip>:7788"},
		{"with a zone", "fe80::1%en0", "<ip>"},
		{"with a zone, in brackets with a port", "[fe80::1%en0]:7788", "<ip>:7788"},
		{"IPv4-mapped", "::ffff:192.0.2.1", "<ip>"},
		{"IPv4-mapped, in brackets with a port", "[::ffff:192.0.2.1]:443", "<ip>:443"},
		{"before the text's colon", "lookup fd22::2: no such host", "lookup <ip>: no such host"},
		{"in prose", "it names 2001:db8::2, fe80::1%en0.100, ::ffff:192.0.2.1. Rotate (or drop fd22::/64).",
			"it names <ip>, <ip>, <ip>. Rotate (or drop <ip>/64)."},
		{"after a backslash that escapes nothing", `\::5`, `\<ip>`},
		{"loopback", "::1, [::1]:7789", "::1, [::1]:7789"},
		{"unspecified", "::, [::]:7788", "::, [::]:7788"},
		{"loopback, IPv4-mapped", "::ffff:127.0.0.1", "::ffff:127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireRedactedAs(t, []slog.Attr{slog.String("v", tc.written)}, []slog.Attr{slog.String("v", tc.left)})
		})
	}
}

// TestTheRedactionHidesAnIPv6AddressAfterAnEscape: an escape whose last
// characters are hex digits is no part of the address after it, and stays
// whole.
func TestTheRedactionHidesAnIPv6AddressAfterAnEscape(t *testing.T) {
	for _, tc := range []struct{ char, text, json string }{
		{"\n", `\n`, `\n`}, {"\b", `\b`, `\u0008`}, {"\u2028", `\u2028`, `\u2028`},
		{"\U000e0001", `\U000e0001`, "\U000e0001"},
	} {
		for kind, escape := range map[string]string{"text": tc.text, "json": tc.json} {
			if line := logLine(t, kind, time.Now(), slog.LevelWarn, slog.String("v", "a "+tc.char+"::5")); !strings.Contains(line, "a "+escape+"::5") {
				t.Fatalf("the %s handler does not write %s before the address:\n%s", kind, escape, line)
			}
		}
		requireRedactedAs(t, []slog.Attr{slog.String("v", "a "+tc.char+"::5")}, []slog.Attr{slog.String("v", "a "+tc.char+"<ip>")})
	}
}

// TestTheRedactionLeavesWhatIsNoAddress: the first group has an address's
// shape and netip.ParseAddr refuses it; the pattern never takes the second.
func TestTheRedactionLeavesWhatIsNoAddress(t *testing.T) {
	for group, values := range map[string][]string{
		"found and refused": {
			"stopped at 23:14:04", "[23:14:04]", "from 00:1b:44:11:3a:b7",
			servertls.FingerprintFromDER([]byte("a certificate")), "262a:1048: no such device",
		},
		"never found": {"262a:1048", "file.go:12:3"},
	} {
		for _, v := range values {
			t.Run(group+"/"+v, func(t *testing.T) {
				requireRedactedAs(t, []slog.Attr{slog.String("v", v)}, []slog.Attr{slog.String("v", v)})
			})
		}
	}
}

// TestTheBundleHidesTheCertificateChecksAddresses: the preflight's
// tls-cert-sans names addresses in prose, comma-separated and before a full
// stop; the bundle hides each and keeps the prose.
func TestTheBundleHidesTheCertificateChecksAddresses(t *testing.T) {
	const (
		summary = "covers all 3 name(s) and 2 address(es) this bridge advertises. Not advertised, since the certificate does not name it: %s, %s. To advertise it: " + servertls.RotationRemediation
		hint    = "clients dialling %s, bridge.example, %s fail TLS hostname verification. " + servertls.RotationRemediation
	)
	s := logTestServer(t, "")
	s.deps.DoctorRun = func(context.Context) *DoctorReport {
		return &DoctorReport{Warn: 1, Checks: []DoctorCheck{{
			Name: "tls-cert-sans", Status: "warn",
			Summary: fmt.Sprintf(summary, "2001:db8::2", "fd22::2"),
			Hint:    fmt.Sprintf(hint, "2001:db8:0:1::c0a8", "192.0.2.7"),
		}}}
	}
	want := fmt.Sprintf("\n[%-4s] %-22s ", "warn", "tls-cert-sans") + fmt.Sprintf(summary, "<ip>", "<ip>") +
		"\n         ↳ " + fmt.Sprintf(hint, "<ip>", "<ip>") + "\n"
	if body := doGet(t, s, "/api/logs/bundle").Body.String(); !strings.Contains(body, want) {
		t.Errorf("the bundle is\n%s\nwant in it%s", body, want)
	}
}
