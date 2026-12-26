package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// B1830: an installed bridge logs JSON, its stderr being a file (logging's
// jsonRequested), and the export, the bundle and the redaction read those
// lines as they read the text handler's.

// logLine is the line the handler kind, "text" or "json", writes for a record
// of that time and level with attrs.
func logLine(t *testing.T, kind string, at time.Time, level slog.Level, attrs ...slog.Attr) string {
	t.Helper()
	var b bytes.Buffer
	r := slog.NewRecord(at, level, "a record", 0)
	r.AddAttrs(attrs...)
	if err := dacLineHandlers[kind](&b).Handle(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// jsonLog is a log of JSON records, an old error, then a recent info record,
// warning and error, and what "Warnings and above" and "Last hour" keep.
func jsonLog(t *testing.T) (log, kept string) {
	t.Helper()
	recent := time.Now().Add(-10 * time.Minute)
	kept = logLine(t, "json", recent, slog.LevelWarn) + "\n" + logLine(t, "json", recent, slog.LevelError) + "\n"
	return logLine(t, "json", time.Now().Add(-2*time.Hour), slog.LevelError) + "\n" +
		logLine(t, "json", recent, slog.LevelInfo) + "\n" + kept, kept
}

// TestStreamFilteredLogReadsJSONRecords: the level and the period filter the
// JSON handler's records, which come out as they stand in the file.
func TestStreamFilteredLogReadsJSONRecords(t *testing.T) {
	log, kept := jsonLog(t)
	var buf bytes.Buffer
	st, err := streamFilteredLog(&buf, writeTempLog(t, log), &logFilter{minLevel: levelWarn, since: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if want := (exportStats{Scanned: 4, Emitted: 2}); st != want || buf.String() != kept {
		t.Errorf("stats %+v, want %+v; the export is\n%s\nwant the recent warning and error\n%s", st, want, buf.String(), kept)
	}
}

// TestLogExportReadsJSONRecords: what the page asks for unless its controls
// are changed downloads the same two records, and the footer counts them.
func TestLogExportReadsJSONRecords(t *testing.T) {
	log, kept := jsonLog(t)
	body := doGet(t, logTestServer(t, log), "/api/logs/export?level=warn&since=1h&redact=false").Body.String()
	if !strings.HasPrefix(body, kept+"\n# --- ") || !strings.Contains(body, "\n# lines:      2 emitted of 4 scanned\n") {
		t.Errorf("the download is\n%s\nwant 2 lines of 4\n%s", body, kept)
	}
}

// TestAMixedLogGoesByEachRecordsClock: one file can hold both handlers'
// records and lines that are no record. In "Last hour" a record goes by its
// own time and another line by the time of the record before it, whichever
// handler wrote that one; under "Warnings and above" no such line is kept, one
// that holds "level":"ERROR" unescaped included.
func TestAMixedLogGoesByEachRecordsClock(t *testing.T) {
	old, recent := time.Now().Add(-2*time.Hour), time.Now().Add(-10*time.Minute)
	lines := []string{
		logLine(t, "json", old, slog.LevelError),
		"a banner after an old JSON record",
		logLine(t, "text", old, slog.LevelError),
		"a banner after an old text record",
		logLine(t, "json", recent, slog.LevelError),
		`a banner after a recent JSON record, peer payload: {"level":"ERROR"}`,
		logLine(t, "text", recent, slog.LevelWarn),
		"a banner after a recent text record",
	}
	for _, tc := range []struct {
		name string
		min  logLevel
		want []string
	}{
		{"everything", levelDebug, lines[4:]},
		{"warnings and above", levelWarn, []string{lines[4], lines[6]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			st, err := streamFilteredLog(&buf, writeTempLog(t, strings.Join(lines, "\n")+"\n"), &logFilter{minLevel: tc.min, since: time.Now().Add(-time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Join(tc.want, "\n") + "\n"; buf.String() != want || st.Scanned != len(lines) || st.Emitted != len(tc.want) {
				t.Errorf("stats %+v; the export is\n%s\nwant\n%s", st, buf.String(), want)
			}
		})
	}
}

// TestTheBundlesWindowReadsJSONRecords: of two JSON records, the bundle holds
// the one inside its 24 hours and not the older one.
func TestTheBundlesWindowReadsJSONRecords(t *testing.T) {
	outside := logLine(t, "json", time.Now().Add(-25*time.Hour), slog.LevelError)
	inside := logLine(t, "json", time.Now().Add(-time.Hour), slog.LevelInfo)
	body := doGet(t, logTestServer(t, outside+"\n"+inside+"\n"), "/api/logs/bundle").Body.String()
	if got := dacLogLines(body); len(got) != 1 || got[0] != inside || !strings.Contains(body, "\n# lines:      1 emitted of 2 scanned\n") {
		t.Errorf("the bundle's records are\n%s\nwant one of 2\n%s", strings.Join(got, "\n"), inside)
	}
}

// TestTheRedactionReadsBothHandlersLines gives redactLogLine each value as
// both of slog's handlers write it, between two other attributes: the value
// must stand in the line as the row says it is escaped, the redaction must
// leave what the row says and the rest of the line as it was, and a JSON line
// must still be JSON. The DAC's own twins are dacLogFixture's.
func TestTheRedactionReadsBothHandlersLines(t *testing.T) {
	for _, tc := range []struct {
		name          string
		value         any
		escaped, left string
	}{
		{"a POSIX path", "/Users/me/Music/a.flac", `/Users/me/Music/a.flac`, `<path>`},
		{"a path with spaces", "/Users/me/Music/Album (Deluxe)/t.flac", `/Users/me/Music/Album (Deluxe)/t.flac`, `<path>`},
		{"a path with parens", "/Users/me/Music/Album(Deluxe)/t.flac", `/Users/me/Music/Album(Deluxe)/t.flac`, `<path>`},
		{"a path with a quote", `/srv/Music/7" single/t.flac`, `/srv/Music/7\" single/t.flac`, `<path>`},
		{"a Windows path", `C:\Users\me\a.flac`, `C:\\Users\\me\\a.flac`, `<path>`},
		{"a Windows path with spaces", `C:\Users\me\My Music\a.flac`, `C:\\Users\\me\\My Music\\a.flac`, `<path>`},
		{"a Windows drive", `D:\`, `D:\\`, `<path>`},
		{"a path in an error", errors.New("open /srv/Music/a.flac: denied"), `open /srv/Music/a.flac: denied`, `open <path> denied`},
		{"a Windows path in an error", errors.New(`open C:\Users\me\a.flac: denied`), `open C:\\Users\\me\\a.flac: denied`, `open <path> denied`},
		{"a path with quotes in an error", errors.New(`open /srv/"Live"/a.flac: denied`), `open /srv/\"Live\"/a.flac: denied`, `open <path>`},
		{"a path an error quotes", fmt.Errorf("open %q: denied", "/srv/a b/c"), `open \"/srv/a b/c\": denied`, `open \"<path>\": denied`},
		{"a path with a quote an error quotes", fmt.Errorf("open %q: denied", `/srv/7" a/c`), `open \"/srv/7\\\" a/c\": denied`, `open \"<path>\": denied`},
		{"a Windows path an error quotes", fmt.Errorf("open %q: denied", `C:\a b\c`), `open \"C:\\\\a b\\\\c\": denied`, `open \"<path>\": denied`},
		{"a Windows drive an error quotes", fmt.Errorf("open %q: denied", `D:\`), `open \"D:\\\\\": denied`, `open \"<path>\": denied`},
		{"a volume an error quotes", errors.New(`volume "C:" is full`), `volume \"C:\" is full`, `volume \"<path> is full`},
		{"an IPv4 address in an error", errors.New("dial tcp 207.241.224.2:443: timeout"), `dial tcp 207.241.224.2:443: timeout`, `dial tcp <ip>:443: timeout`},
		{"a LAN address", "192.168.0.42", `192.168.0.42`, `<ip>`},
		{"a bracketed IPv6 address", "[fd22:b3fa:2e94::2]:17788", `[fd22:b3fa:2e94::2]:17788`, `<ip>:17788`},
		{"a loopback URL stays", "http://127.0.0.1:7789/", `http://127.0.0.1:7789/`, `http://127.0.0.1:7789/`},
		{"a version stays", "0.1.8", `0.1.8`, `0.1.8`},
		{"a relative path stays", "Artist/Album/track.flac", `Artist/Album/track.flac`, `Artist/Album/track.flac`},
		{"a URL stays", "https://archive.org/download/mbid-x", `https://archive.org/download/mbid-x`, `https://archive.org/download/mbid-x`},
	} {
		t.Run(tc.name+"/json", func(t *testing.T) {
			requireRedacted(t, "json", tc.value, `"v":"`+tc.escaped+`"`, `"v":"`+tc.left+`"`)
		})
		t.Run(tc.name+"/text", func(t *testing.T) {
			// The text handler quotes and escapes a value only where it holds
			// a space, a quote or an equals sign.
			if raw := fmt.Sprint(tc.value); !strings.ContainsAny(raw, ` "=`) {
				requireRedacted(t, "text", tc.value, "v="+raw, "v="+tc.left)
				return
			}
			requireRedacted(t, "text", tc.value, `v="`+tc.escaped+`"`, `v="`+tc.left+`"`)
		})
	}
	// A list, which the JSON handler writes with a quote between the bracket
	// and the address: mdns logs the addresses it advertises as one. A list of
	// one number is no address, and must stay one to be JSON.
	for _, tc := range []struct {
		name           string
		value          any
		json, jsonLeft string
		text, textLeft string
	}{
		{"a list of one IPv6 address", []string{"fd22:b3fa:2e94::2"}, `["fd22:b3fa:2e94::2"]`, `["<ip>"]`, `[fd22:b3fa:2e94::2]`, `<ip>`},
		{"a list of the loopback one stays", []string{"::1"}, `["::1"]`, `["::1"]`, `[::1]`, `[::1]`},
		{"a list of one number stays", []int{12}, `[12]`, `[12]`, `[12]`, `[12]`},
	} {
		t.Run(tc.name+"/json", func(t *testing.T) { requireRedacted(t, "json", tc.value, `"v":`+tc.json, `"v":`+tc.jsonLeft) })
		t.Run(tc.name+"/text", func(t *testing.T) { requireRedacted(t, "text", tc.value, "v="+tc.text, "v="+tc.textLeft) })
	}
}

// requireRedacted has the handler kind write value as the attribute v, which
// must read written in its line, and redacts the line, which must hold left
// in its place, be as it was otherwise and, from the JSON handler, be JSON.
func requireRedacted(t *testing.T, kind string, value any, written, left string) {
	t.Helper()
	line := logLine(t, kind, time.Now(), slog.LevelInfo, slog.String("before", "b"), slog.Any("v", value), slog.Int("after", 1))
	if strings.Count(line, written) != 1 {
		t.Fatalf("the handler wrote\n%s\nwant %s in it once", line, written)
	}
	got := redactLogLine(line)
	if want := strings.Replace(line, written, left, 1); got != want {
		t.Errorf("the redaction gives\n%s\nwant\n%s", got, want)
	}
	if kind == "json" && !json.Valid([]byte(got)) {
		t.Errorf("the redaction breaks the line's JSON:\n%s", got)
	}
}
