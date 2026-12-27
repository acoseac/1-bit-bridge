package logging

import (
	"bytes"
	"fmt"
	"log"
	"log/slog"
	"regexp"
	"strconv"
	"testing"
)

// The FLAC library's note as github.com/mewkiz/flac v1.0.14 logs it for every
// frame at each of its two rates, and a line of another library. The tests
// hold copies of their own, never the filter's text: that one shortened by
// mistake has to turn a test here red.
const (
	flacNote176400 = "frame.Frame.parseHeader: The flac library test cases do not yet include any audio files with sample rate 176400. If possible please consider contributing this audio sample to improve the reliability of the test cases."
	flacNote24000  = "frame.Frame.parseHeader: The flac library test cases do not yet include any audio files with sample rate 24000. If possible please consider contributing this audio sample to improve the reliability of the test cases."
	otherLibrary   = "http: TLS handshake error from 192.0.2.7:51514: EOF"
)

// infoRecord is how each form of the log writes an Info record of one quoted
// message, the time's value left out, as recordTime takes it out of the log.
var (
	infoRecord = map[string]string{
		"text": "time= level=INFO msg=%s\n",
		"json": `{"time":"","level":"INFO","msg":%s}` + "\n",
	}
	recordTime = regexp.MustCompile(`(?m)^(time=|\{"time":")[0-9TZ:.+-]+`)
)

// inEachForm runs Init on a buffer in the text form and in the JSON form, and
// hands run each buffer.
func inEachForm(t *testing.T, run func(t *testing.T, form string, buf *bytes.Buffer)) {
	for _, form := range []string{"text", "json"} {
		t.Run(form, func(t *testing.T) {
			resetOnce(t)
			t.Setenv(FormatEnvVar, form)
			var buf bytes.Buffer
			Init(&buf)
			run(t, form, &buf)
		})
	}
}

// requireInfoRecords fails unless the log is one Info record for each of msgs,
// in their order, each message unchanged, and nothing else.
func requireInfoRecords(t *testing.T, form string, buf *bytes.Buffer, msgs ...string) {
	t.Helper()
	var want string
	for _, msg := range msgs {
		want += fmt.Sprintf(infoRecord[form], strconv.Quote(msg))
	}
	if got := recordTime.ReplaceAllString(buf.String(), "$1"); got != want {
		t.Errorf("the log, its times taken out, holds:\n%s\nwant:\n%s", got, want)
	}
}

// TestInitDropsTheFLACLibrarysNote pins what Init's filter is for: neither
// rate's note reaches the log, and the line another library writes next does.
func TestInitDropsTheFLACLibrarysNote(t *testing.T) {
	inEachForm(t, func(t *testing.T, form string, buf *bytes.Buffer) {
		log.Print(flacNote176400)
		log.Print(flacNote24000)
		log.Print(otherLibrary)
		requireInfoRecords(t, form, buf, otherLibrary)
	})
}

// TestInitKeepsEveryOtherLine pins that the filter drops nothing else, the
// lines closest to the note included.
func TestInitKeepsEveryOtherLine(t *testing.T) {
	logPackage := func(line string) { log.Print(line) }
	for _, tc := range []struct {
		name  string
		write func(string)
		line  string
	}{
		{"the note inside a line", logPackage, "flac: " + flacNote176400},
		{"a line that differs from the note only just before its rate", logPackage,
			"frame.Frame.parseHeader: The flac library test cases do not yet include any audio files with sample rates above 192000."},
		{"an empty line", logPackage, ""},
		{"the library's line on a bit depth", logPackage, "frame.Frame.Hash: support for 20-bit sample size not yet implemented"},
		{"the note and a second line in one call", logPackage, flacNote176400 + "\n" + otherLibrary},
		{"the note through slog", func(line string) { slog.Info(line) }, flacNote176400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inEachForm(t, func(t *testing.T, form string, buf *bytes.Buffer) {
				tc.write(tc.line)
				requireInfoRecords(t, form, buf, tc.line)
			})
		})
	}
}

// TestADroppedWriteIsAnsweredInFull pins that the writer Init leaves on the
// log package answers the note as a write that landed, and logs nothing.
func TestADroppedWriteIsAnsweredInFull(t *testing.T) {
	inEachForm(t, func(t *testing.T, _ string, buf *bytes.Buffer) {
		p := []byte(flacNote176400 + "\n")
		if n, err := log.Writer().Write(p); n != len(p) || err != nil || buf.Len() != 0 {
			t.Errorf("Write answered %d, %v and logged %d bytes; want %d, <nil> and 0", n, err, buf.Len(), len(p))
		}
	})
}
