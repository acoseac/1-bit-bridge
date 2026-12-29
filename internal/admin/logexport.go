// Log export: filter the bridge's on-disk log by minimum level and age,
// optionally redacting host-identifying detail, and stream the result as a
// download.
//
// # Why this parses the file's lines, in two forms
//
// logging.Init installs slog's JSON handler where stderr is no terminal, as
// under every service, and its text handler otherwise (BRIDGE_LOG_FORMAT names
// one outright), and the service units redirect stdout AND stderr to one file.
// So the log is a mix, line by line: records of either handler
// (`{"time":"…","level":"INFO","msg":…}`, `time=… level=INFO msg=…`)
// interleaved with the unstructured startup banner the CLI prints to stdout
// (version line, library name, TLS fingerprint block). There is no second copy
// to read — the file IS the log — so filtering means parsing it back.
//
// Both handlers write the time and then the level as a record's first two
// fields, which makes a strict prefix parse both cheap and self-limiting: a
// line that does not start that way is unstructured by definition, and is
// treated as such rather than guessed at.
package admin

import (
	"bufio"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"
)

// maxLogScanBytes bounds how much of the log one export reads.
//
// Nothing rotates the bridge's log today, so the file is unbounded and a
// long-lived bridge can carry hundreds of MiB. The scan therefore starts from
// the END minus this budget rather than at byte zero: the operator asking for
// "the last hour" wants the tail, and reading forward from the start of a
// 500 MiB file to find it would be pure waste.
//
// The cost is that "Everything" on a very large log returns the last 64 MiB,
// not all of it — which is why exportStats carries Truncated and every writer
// emits a footer saying so. A silent partial export would be the worse bug.
const maxLogScanBytes = 64 << 20

// maxLogLineBytes caps a single line. A panic record carries a full
// debug.Stack() (both handlers quote it, so it stays one physical line), which
// comfortably exceeds bufio.Scanner's 64 KiB default — that default would have
// aborted the scan at the first panicking-file record, i.e. exactly the line an
// operator is exporting the log to find.
const maxLogLineBytes = 4 << 20

// logLevel orders the slog levels for "this level and above" filtering.
//
// Ordered, not a set, deliberately. Exact-level matching lets an operator
// export "warnings" and silently omit every ERROR — the worst events missing
// from the file they are about to attach to a bug report.
type logLevel int

const (
	levelDebug logLevel = iota
	levelInfo
	levelWarn
	levelError
	// levelNone marks a line with no parseable level: the CLI banner that
	// shares this file. Not a severity — see keepUnstructured.
	levelNone
)

// parseLogLevelName maps the wire vocabulary (the `level=` filter value) onto
// the ordering. Unknown values are rejected by the caller rather than silently
// defaulting, so a typo'd query can't quietly widen an export.
func parseLogLevelName(s string) (logLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug", "all", "": // "" = the UI's default "everything"
		return levelDebug, true
	case "info":
		return levelInfo, true
	case "warn", "warning":
		return levelWarn, true
	case "error":
		return levelError, true
	}
	return levelDebug, false
}

// levelFromRecord maps a record's level, as either handler writes it, onto
// the ordering.
//
// Handles the offset form slog gives non-standard levels ("WARN+1",
// "ERROR+4") by matching on the base name, so a custom level sorts with its
// neighbours instead of falling through to levelNone and being mistaken for
// banner text.
func levelFromRecord(tok string) logLevel {
	switch {
	case strings.HasPrefix(tok, "ERROR"):
		return levelError
	case strings.HasPrefix(tok, "WARN"):
		return levelWarn
	case strings.HasPrefix(tok, "INFO"):
		return levelInfo
	case strings.HasPrefix(tok, "DEBUG"):
		return levelDebug
	}
	return levelNone
}

// recordRe matches the time and the level a record begins with, as TextHandler
// writes them and as JSONHandler does.
var recordRe = regexp.MustCompile(`^(?:time=([^ ]*) level=([^ ]*)|\{"time":"([^"]*)","level":"([^"]*)")`)

// parseLogLine extracts the level and timestamp from one line.
//
// Returns levelNone when the line is not a structured record. Both fields are
// read as a strict prefix (recordRe) because that is what the handlers
// guarantee; scanning the whole line for the level instead would match the
// text inside a msg, or an attribute that has its name.
func parseLogLine(line string) (logLevel, time.Time) {
	m := recordRe.FindStringSubmatch(line)
	if m == nil {
		return levelNone, time.Time{}
	}
	// One form matched, so the other's groups are empty.
	lvl := levelFromRecord(m[2] + m[4])
	if lvl == levelNone {
		return levelNone, time.Time{}
	}
	// RFC3339Nano covers TextHandler's millisecond form too. A record whose
	// timestamp will not parse still counts as structured — its level is
	// usable, and only the age filter degrades (see logFilter.keep).
	ts, err := time.Parse(time.RFC3339Nano, m[1]+m[3])
	if err != nil {
		return lvl, time.Time{}
	}
	return lvl, ts
}

// logFilter decides which lines survive an export.
type logFilter struct {
	// minLevel keeps this level and every more severe one.
	minLevel logLevel
	// since drops records older than this instant. Zero = no age bound.
	since time.Time
	// redact rewrites host-identifying detail. See redactLogLine.
	redact bool

	// lastTS carries the most recent parsed timestamp forward so an
	// unstructured line can be age-filtered by its neighbours. Banner lines
	// have no clock of their own, and dropping them from a time-bounded
	// export purely for that reason would lose the version and library
	// header that makes the rest interpretable.
	lastTS time.Time
}

// keepUnstructured reports whether banner lines belong in this export.
//
// Only when no level filter is active. Under "warnings and above" a banner
// line is not an event of that severity, so carrying it would misrepresent the
// filter; under "Everything" it is exactly the context the operator wants. The
// bundle sidesteps the question by recording version/platform in its own
// header rather than relying on the banner surviving.
func (f *logFilter) keepUnstructured() bool { return f.minLevel == levelDebug }

// keep applies the filter to one line, returning the text to emit.
func (f *logFilter) keep(line string) (string, bool) {
	lvl, ts := parseLogLine(line)
	if lvl == levelNone {
		if !f.keepUnstructured() {
			return "", false
		}
		// Age-gate by the previous record's clock. Unknown (nothing parsed
		// yet — banner at the very top of the scan) keeps the line: at worst
		// it adds a few lines of header to a windowed export.
		if !f.since.IsZero() && !f.lastTS.IsZero() && f.lastTS.Before(f.since) {
			return "", false
		}
		return f.render(line), true
	}
	if !ts.IsZero() {
		f.lastTS = ts
	}
	if lvl < f.minLevel {
		return "", false
	}
	// An unparseable timestamp fails OPEN against the age bound: the record's
	// severity already qualified it, and dropping it for a malformed clock
	// would hide exactly the corrupted-line case worth seeing.
	if !f.since.IsZero() && !ts.IsZero() && ts.Before(f.since) {
		return "", false
	}
	return f.render(line), true
}

func (f *logFilter) render(line string) string {
	if f.redact {
		return redactLogLine(line)
	}
	return line
}

var (
	// dacTextRe and dacJSONRe match the dac attribute the player's DSD
	// migration names a DAC by (cmd/bridge's dacLabel: the DAC's USB IDs,
	// vvvv:pppp, then its product string), quoted, as slog's text handler
	// writes it (dac="…", the key at the line's start or after white space)
	// and as its JSON handler does ("dac":"…", the key at the line's start or
	// after white space, a { or a ,), with any spacing around the key and the
	// = or the :. The quoted value is read whole, to its own closing quote:
	// both handlers escape a quote and a backslash in it (\" and \\), and a
	// product string may hold either (dacprofile's checkProduct refuses only
	// an empty string, white space around it, NUL, CR, LF and bytes that are
	// not UTF-8), so a rule that stopped at the next quote would leave the
	// rest of the product string behind. Only a value that begins with the
	// IDs, then a space or its end, is matched, and the IDs are kept.
	dacTextRe = regexp.MustCompile(`(^|\s)(dac\s*=\s*)"([0-9a-fA-F]{4}:[0-9a-fA-F]{4})(?: (?:[^"\\]|\\.)*)?"`)
	dacJSONRe = regexp.MustCompile(`(^|[\s{,])("dac"\s*:\s*)"([0-9a-fA-F]{4}:[0-9a-fA-F]{4})(?: (?:[^"\\]|\\.)*)?"`)
	// signInLinkRe matches an address under Tailscale's login host, as the
	// built-in node prints its sign-in link, to white space, a quote or an
	// escape.
	signInLinkRe = regexp.MustCompile(`https://login\.tailscale\.com/[^\s"\\]*`)
	// quotedPathRe matches an absolute path inside a quoted value, to the
	// CLOSING QUOTE rather than to the first space.
	//
	// This is the common case and it has to come before the unquoted rules.
	// JSONHandler quotes every string and TextHandler any value containing a
	// space, and music paths contain spaces constantly ("Album (Deluxe)",
	// "The Dark Side of the Moon") — so the unquoted rule below, which stops
	// at whitespace, would redact `/Music/Album` and leave
	// ` (Deluxe)/track.flac` sitting in the output. Matching to the quote
	// removes the whole value. A quote in the path is escaped and does not end
	// it, and a drive's backslash is read with what follows it: `"D:\\"` ends
	// there, and in `\"C:\"` it is the quote's.
	quotedPathRe = regexp.MustCompile(`"(?:/|[A-Za-z]:\\[^"])(?:[^"\\]|\\.)*"`)
	// escapedPathRe matches the path an error's text quotes with %q, whose
	// quotes the handler escaped (`"err":"open \"/srv/a b\": …"`), up to its
	// own closing one: what %q had escaped inside it (`\\\"`, `\\\\`) is read
	// whole. It comes before quotedPathRe, which would take the rest of the
	// error's text along.
	escapedPathRe = regexp.MustCompile(`\\"(?:/|[A-Za-z]:\\\\(?:\\\\)?)(?:[^"\\]|\\[^"\\]|\\\\(?:[^"\\]|\\.))*\\"`)
	// absPathRe matches a POSIX absolute path in a position where a path can
	// legitimately start: line start, whitespace, `=`, a quote, or an opening
	// bracket / paren / comma.
	//
	// `:` is deliberately NOT in the prefix class — that is what keeps this
	// off the "//" of a URL, whose preceding character is always the scheme
	// colon. The bracket and comma had to be ADDED: the startup banner prints
	// its roots as `(roots: [/srv/Music /srv/More])`, so a class of only
	// whitespace/quote/equals matched none of them and the banner leaked
	// every library path (caught by the handler tests, not by review).
	//
	// The path body stays greedy over `]` and `)`. A real album directory
	// contains parens — `/Music/Album (Deluxe)/track.flac` — and stopping at
	// one would leave the tail of the path visible, which is a worse failure
	// than swallowing a closing bracket. It takes an escape (`\"`, `\\`) whole:
	// the backslash alone would leave a quote that ends the value early.
	absPathRe = regexp.MustCompile(`(^|[\s="\[(,])(/(?:[^\s"=\\]|\\["\\]?)*/(?:[^\s"=\\]|\\["\\]?)*)`)
	// winPathRe matches a drive-letter path (`C:\Users\…`, `C:\\Users\\…`).
	winPathRe = regexp.MustCompile(`(^|[\s="\[(,])([A-Za-z]:\\["\\]?(?:[^\s"=\\]|\\["\\]?)*)`)
	// ipv4Re matches a dotted quad. Four octets, so version strings like
	// "0.1.8" cannot match.
	ipv4Re = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	// ipv6Re finds what may be an IPv6 address, for ipv6Len to decide: a whole
	// run of hex digits and at least two colons, with the dotted tail of an
	// IPv4-mapped address and a zone where they follow. An escape the handlers
	// write is a match of its own, passed over: its last characters may be hex
	// digits (\u2028, \b), and are no part of an address after it.
	ipv6Re = regexp.MustCompile(`\\(?:u[0-9a-fA-F]{4}|U[0-9a-fA-F]{8}|x[0-9a-fA-F]{2}|[abfnrtv\\"])|` +
		`[0-9a-fA-F]*:[0-9a-fA-F]*:[0-9a-fA-F:]*(?:(?:\.\d{1,3}){3})?(?:%[0-9A-Za-z_-]+(?:\.[0-9A-Za-z_-]+)*)?`)
)

// redactLogLine removes the two classes of host-identifying detail the
// bridge's own privacy commitment names: absolute filesystem paths and IP
// addresses.
//
// Deliberately CONSERVATIVE about what it is. This makes a log safe to paste
// into a public issue in the ordinary case; it is not an anonymiser, and the
// UI says so rather than implying a guarantee. Library-RELATIVE paths
// (`path=Artist/Album/track.flac`) are kept — they carry no host or account
// detail and are usually the whole reason the line is being read.
//
// Loopback addresses survive on purpose: 127.0.0.1 and ::1 identify nobody,
// and blanking them would make the admin/listener lines unreadable for no
// privacy gain.
//
// Beside those, it drops a DAC's product string from the player's lines that
// name a DAC and keeps the DAC's USB IDs (dacTextRe, dacJSONRe; B882L): a
// unit's product string can hold its serial and its port. And it replaces
// Tailscale's sign-in links (signInLinkRe; B1982): whoever opens one can add
// this bridge's node to a tailnet of their own.
//
// Known limitation, stated rather than hidden: an UNQUOTED absolute path
// containing a space leaves its tail behind, because the unquoted rule stops
// at whitespace and there is no closing delimiter to run to. Such text is the
// startup banner's `(roots: [/srv/My Music])`, and an error that names a path
// without quoting it (`open /srv/My Music/a.flac: …`); a spaced path that is a
// value of its own is quoted, and takes the quoted rule. Widening the unquoted
// rule past whitespace would swallow the rest of the LINE, which is the worse
// failure: it would eat the log message itself. And on a line no handler
// wrote, a folder in plain quotes that ends in a backslash
// (`root "D:\My Music\"`) keeps the end of its name (`"<path> Music\"`), the
// backslash read as an escape of the quote; nothing in the bridge prints a path
// that way.
//
// Every rule reads an escape whole, so a JSON record is still JSON after it.
func redactLogLine(line string) string {
	// The DAC's attribute before every other rule, so that each product string
	// goes as its handler wrote it, before a path rule has read any of it.
	line = dacTextRe.ReplaceAllString(line, `${1}${2}"${3}"`)
	line = dacJSONRe.ReplaceAllString(line, `${1}${2}"${3}"`)
	line = signInLinkRe.ReplaceAllString(line, "<sign-in link>")
	// Quoted first: it is the more specific rule, and once it has replaced a
	// value there is no '/' left inside for the unquoted rules to re-match.
	line = escapedPathRe.ReplaceAllString(line, `\"<path>\"`)
	line = quotedPathRe.ReplaceAllString(line, `"<path>"`)
	line = absPathRe.ReplaceAllString(line, "${1}<path>")
	line = winPathRe.ReplaceAllString(line, "${1}<path>")
	// Before the IPv4 rule, which would take the end of ::ffff:192.0.2.1 and
	// leave its head.
	line = hideIPv6(line)
	line = ipv4Re.ReplaceAllStringFunc(line, func(ip string) string {
		if strings.HasPrefix(ip, "127.") || ip == "0.0.0.0" {
			return ip
		}
		return "<ip>"
	})
	return line
}

// hideIPv6 puts <ip> in the place of each IPv6 address in line, and of the
// brackets around it where it has them ([fd22::2]:7788).
func hideIPv6(line string) string {
	var b strings.Builder
	kept, escape := 0, 0 // where the text not yet written begins, and where the last escape ends
	for _, m := range ipv6Re.FindAllStringIndex(line, -1) {
		from, to := m[0], m[1]
		if line[from] == '\\' {
			escape = to
			continue
		}
		// Part of a longer word (file.go:12:3), which an escape before it is not.
		if from > escape && isWordByte(line[from-1]) || to < len(line) && isWordByte(line[to]) {
			continue
		}
		n := ipv6Len(line[from:to])
		if n == 0 {
			continue
		}
		to = from + n
		if strings.HasSuffix(line[:from], "[") && strings.HasPrefix(line[to:], "]") {
			from, to = from-1, to+1
		}
		b.WriteString(line[kept:from])
		b.WriteString("<ip>")
		kept = to
	}
	if kept == 0 {
		return line
	}
	b.WriteString(line[kept:])
	return b.String()
}

// ipv6Len is how much of a candidate of ipv6Re's is an IPv6 address to hide:
// all of it, all but the text's own colon after it ("lookup fd22::2: no such
// host"), or none. netip.ParseAddr decides, so a time, a MAC address and a
// certificate fingerprint stay as they are; the loopback and the unspecified
// address stay too, IPv4-mapped ones included.
func ipv6Len(candidate string) int {
	addr, err := netip.ParseAddr(candidate)
	if err != nil {
		candidate = strings.TrimSuffix(candidate, ":")
		addr, err = netip.ParseAddr(candidate)
	}
	if a := addr.Unmap(); err != nil || a.IsLoopback() || a.IsUnspecified() {
		return 0
	}
	return len(candidate)
}

// isWordByte reports whether c is part of a word as a regexp's \b reads one.
func isWordByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// exportStats is what the footer reports.
type exportStats struct {
	// Scanned / Emitted are line counts, so a filter that produced nothing
	// reads as "0 of 12,431" rather than an empty file with no explanation.
	Scanned int
	Emitted int
	// Truncated is set when the scan started mid-file because the log
	// exceeded maxLogScanBytes.
	Truncated bool
	// LineTooLong is set when a record exceeded maxLogLineBytes and the scan
	// stopped there. Surfaced rather than swallowed: the export is short, and
	// the operator needs to know why.
	LineTooLong bool
}

// streamFilteredLog writes the filtered log to w and returns what it did.
//
// The caller has already set response headers, so a mid-stream failure cannot
// change the status code — which is why the footer, not the HTTP status,
// carries the truncation signal.
func streamFilteredLog(w io.Writer, path string, f *logFilter) (exportStats, error) {
	var st exportStats
	file, err := os.Open(path)
	if err != nil {
		return st, err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return st, err
	}
	if info.Size() > maxLogScanBytes {
		if _, err := file.Seek(info.Size()-maxLogScanBytes, io.SeekStart); err != nil {
			return st, err
		}
		st.Truncated = true
	}

	br := bufio.NewReaderSize(file, 256<<10)
	if st.Truncated {
		// The seek landed mid-record. Discard to the next newline so the
		// first emitted line is a whole one — a half line would fail the
		// prefix parse and be misread as banner text.
		if _, err := br.ReadString('\n'); err != nil && err != io.EOF {
			return st, err
		}
	}

	sc := bufio.NewScanner(br)
	sc.Buffer(make([]byte, 0, 64<<10), maxLogLineBytes)
	bw := bufio.NewWriterSize(w, 64<<10)
	for sc.Scan() {
		st.Scanned++
		if out, ok := f.keep(sc.Text()); ok {
			st.Emitted++
			if _, err := bw.WriteString(out); err != nil {
				return st, err
			}
			if err := bw.WriteByte('\n'); err != nil {
				return st, err
			}
		}
	}
	if err := sc.Err(); err != nil {
		if err == bufio.ErrTooLong {
			st.LineTooLong = true
		} else {
			_ = bw.Flush()
			return st, err
		}
	}
	return st, bw.Flush()
}

// writeExportFooter appends the provenance every exported log carries.
//
// Always emitted, including on a clean full export: an operator reading the
// file later — or a maintainer reading it in an issue — needs to know whether
// they are holding the whole log, and whether it was redacted, without having
// to ask.
func writeExportFooter(w io.Writer, st exportStats, f *logFilter, sinceLabel string) {
	fmt.Fprintf(w, "\n# --- 1-bit-bridge log export ---\n")
	fmt.Fprintf(w, "# generated:  %s\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Fprintf(w, "# level:      %s and above\n", levelLabel(f.minLevel))
	fmt.Fprintf(w, "# period:     %s\n", sinceLabel)
	fmt.Fprintf(w, "# redacted:   %t", f.redact)
	if f.redact {
		fmt.Fprintf(w, " (absolute paths and non-loopback IPs replaced; not an anonymiser)")
	}
	fmt.Fprintf(w, "\n# lines:      %d emitted of %d scanned\n", st.Emitted, st.Scanned)
	if st.Truncated {
		fmt.Fprintf(w, "# TRUNCATED:  log exceeds %d MiB; only the most recent %d MiB were scanned\n",
			maxLogScanBytes>>20, maxLogScanBytes>>20)
	}
	if st.LineTooLong {
		fmt.Fprintf(w, "# TRUNCATED:  a record exceeded %d MiB and the scan stopped there\n",
			maxLogLineBytes>>20)
	}
}

func levelLabel(l logLevel) string {
	switch l {
	case levelError:
		return "error"
	case levelWarn:
		return "warn"
	case levelInfo:
		return "info"
	default:
		return "debug"
	}
}

// parseSincePreset maps the UI's relative-period vocabulary onto a lower
// bound, plus a human label for the footer.
//
// Presets rather than absolute datetimes: the question an operator actually
// asks is "what happened just now", and a relative window answers it without a
// date picker or a timezone to get wrong. An unknown value is rejected by the
// caller — quietly falling back to "everything" would hand back a far larger
// file than was asked for.
func parseSincePreset(s string, now time.Time) (time.Time, string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "all":
		return time.Time{}, "everything on disk", true
	case "15m":
		return now.Add(-15 * time.Minute), "last 15 minutes", true
	case "1h":
		return now.Add(-time.Hour), "last hour", true
	case "24h":
		return now.Add(-24 * time.Hour), "last 24 hours", true
	case "7d":
		return now.Add(-7 * 24 * time.Hour), "last 7 days", true
	}
	return time.Time{}, "", false
}
