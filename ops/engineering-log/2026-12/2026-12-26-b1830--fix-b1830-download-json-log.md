## 2026-12-26 — B1830: the console's log download reads the bridge's JSON records

"Download log" on the Diagnostics page, by default "Warnings and above" and "Last hour", gave a nearly empty
file from an installed bridge that had logged errors. `logging.Init` writes JSON wherever stderr is a file, as
under every service, and the export read the text handler's records alone.

### On 6dbc8ba4, which this builds on

- **A JSON record had no level and no time**, so it counted as banner text: dropped at every level but
  "Everything", and there not held to the period. The bug report bundle, which takes the last 24 hours, took
  such records whatever their age, up to its 2,000 lines.
- **The hiding stopped at an escaped quote**, in either handler's lines. A path that holds a quote, or one an
  error quotes, went in part or took the rest of the error along, and a JSON line was no JSON afterwards.
- **The bundle's button sent `redact=false`** while the download's box was not ticked, as the page opens, over
  the server's default and the page's own words.

### What holds now

- `recordRe`, one pattern anchored at the line's start, reads the time and the level of either form. A line that
  does not begin with a time is no record, nor is a JSON line that ends inside its level; a text line counts as
  soon as the level's name is whole. A time that does not parse leaves the record its level. One file may hold
  both forms, and a banner goes by the record before it, whichever it is.
- The lines come out as the file has them, after the hiding, whose rules read an escape whole. `escapedPathRe`
  is new: it takes a path an error quotes, up to that path's own closing quote.
- A JSON list of one IPv6 address is hidden, as the text handler's form of it was. A list of one number (`[12]`),
  which the old rule took for an address, stays.
- The bundle's button sends no `redact`. The box is the download's, and the page says so.

### Settled on the way

- The bundle may hold fewer lines than before: JSON records older than 24 hours are gone from it, as its
  heading says.
- The DAC's rule still runs before the path rules. B882L's reason for that, a path rule that ended at an escaped
  quote, is gone: over 254,132 lines with random product strings either order keeps the USB IDs and nothing else
  of the label, where with the base's path rules 161,792 came out wrong in the later place. A row of
  `TestTheDACRuleReadsTheWholeQuotedValue` tells the orders apart again.

### Tests and controls

The records come from slog's own handlers, but for the lines no handler writes (cut off, or with a bad time).
Red on the base, as predicted: `TestStreamFilteredLogReadsJSONRecords`, `TestLogExportReadsJSONRecords`,
`TestAMixedLogGoesByEachRecordsClock`, `TestTheBundlesWindowReadsJSONRecords`, the eight rows of
`TestParseLogLine` that are JSON records, `TestTheBundleButtonLeavesTheRedactionToTheServer`,
`TestTheDiagnosticsPageSaysWhatItsRedactionBoxCovers`, and in `TestTheRedactionReadsBothHandlersLines` the rows
with a quote in the path or around it, the list of one address in JSON and the list of one number. The JSON
twins of the other paths, of the addresses and of the DAC were green there already.

Each control was one edit of the committed `logexport.go`, given to `go test` through `-overlay`, and red where
predicted and nowhere else:

- a JSON record's time not read: the old error stays in "Last hour" (3 of 4 lines, want 2), with the mixed log,
  the bundle and seven parse rows;
- the level looked for anywhere in the line: the parse rows of a record with no leading level, of one with no
  time and of a payload further in, and the banner that holds one;
- `quotedPathRe` as the base has it: the path with a quote and the quoted volume, in both forms;
- the DAC's rule after the path rules: its new row alone.

A random comparison, not committed, put values made of paths, quotes, backslashes, control characters and
nested quoting through both handlers: 360,858 lines over four seeds, with 4,760,308 names looked for. No JSON
line was broken (the base's rules broke 116,379 of 180,429), every text value still read back, what follows the
value stood, no name the base's rules hid came back, and none stayed in a JSON line that its text twin hid.
Five rule sets, each weakened to break one of these, were caught.

### Checks

On go1.27.5 and node v22, linux/amd64, with the release tags: `gofmt -l` lists nothing in the two packages,
`go vet ./internal/admin ./internal/logging` is clean and `make docs-check` passes. Each listed test ran once, the
packages split over several processes:

| Tests | Result |
|---|---|
| `internal/admin` | 1,440 pass; one skips for want of a volume that folds letter case |
| `internal/logging` and its `loggingtest` | 22 pass |
| `cmd/bridge`'s sweeps of the whole tree | 27 pass; one skips, as it needs root |
| the export's tests and `internal/logging` under `-race` | 48 pass |

`make test`, `make build-all` and the whole of `internal/admin` under `-race` were not run, and nothing was run on
Windows or macOS, in a browser or against an installed service.

### Round 2

JSON lines already reached the bundle, and the download at "Everything", on 6dbc8ba4; round 1 let them through the
other levels too. Two promises of the hiding did not hold for them, or for the text handler's lines:

- **An IPv6 address without brackets stayed**, as on the base: a warning's `addr` (`internal/api`), a login's
  `ip`, the `host` the console refuses, the lists of several that `internal/mdns` logs, and the certificate
  check's prose in the bundle. Of `::ffff:192.0.2.1` the IPv4 rule left the head. `ipv6Re` now finds what may be
  an address, a whole run of hex digits and at least two colons with its dotted tail and its zone, and
  `netip.ParseAddr` decides, before the IPv4 rule. A time, a MAC address, a certificate fingerprint, a USB ID and
  `file.go:12:3` stay as they are, and so do the loopback and the unspecified address. A time in brackets
  (`[23:14:04]`), which the old rule hid, stays too. A list keeps its brackets, its quotes and its commas.
- **The bundle took `redact=false`**, which a console tab open across the update still sends for its unticked box.
  It is redacted now whatever is asked, and so is the error of a log that does not open, which names its path.

Red on 4040f5fa, as predicted: `TestTheRedactionHidesTheAddressesTheBridgeLogs`,
`TestTheRedactionHidesAnIPv6AddressAfterAnEscape`, `TestTheBundleHidesTheCertificateChecksAddresses`,
`TestLogBundleIsRedactedWhateverIsAsked`, `TestTheBundleHidesAnUnreadableLogsPath`, the two DAC tests that now ask
the bundle with `redact=false`, seven rows of `TestTheRedactionHidesAnIPv6AddressWhereverItStands`, and
`[23:14:04]` in `TestTheRedactionLeavesWhatIsNoAddress`; the eighth row, the plain backslash of the third commit,
fails there too. The addresses in brackets with a port, all but the IPv4-mapped one, the loopback and the
unspecified ones and the other rows of what is no address were green there.

The control took every candidate, whatever `netip.ParseAddr` said. The five rows of what the pattern finds and the
parser refuses went red, and one test nobody had predicted: round 1's IPv4 address with a port before a colon
(`192.0.2.7:443: `), whose end is such a candidate too. The package's other 1,445 tests stood.

Not committed: random addresses among punctuation, brackets and escapes, through both handlers. All 193,107 lines
with an address lost it and kept what stood around it, and all 64,511 with a run of groups that is no address came
out as written. Its first run found what the round's third commit mends, a plain backslash before `::5` read as an
escape. The hiding reads 5.2 to 5.5 MiB/s, where the base's rules read 6.4 to 6.7 in the same run.

The machine holds no bridge's log, so this branch's bridge ran once on loopback, its output in the log its console
reads, as a service has it, and refused two requests that named an IPv6 host. It wrote 17 lines, 7 of them JSON
records. The download as the page asks for it by default gave the two warnings. The redacted download and the
bundle, asked with `redact=false` too, held neither of the two addresses nor the run's folder. Against round 1's
rules those two warnings alone came out otherwise, their address now hidden. So did 12 of the 7,386 lines that
round 1's test runs printed, each for an address now hidden.

On this round's code: `internal/admin` in full, 1,447 tests by name declared, started and finished, 1,446 pass and
the one skip of round 1, and the same again under `-race`, which round 1 had not run; the 30 tests of the hiding,
the export and the bundle three times each under `-race`; the same sweeps of `cmd/bridge`; `go vet ./...`, and for
Windows and macOS over `internal/admin` and `internal/logging`; `gofmt -l .` and `make docs-check` clean.

### After round 2's review

Two of its findings were of the same kind. A redacted download whose log could not be opened or read ended with the
error as it stood, the log's path in it. And the bundle's own lines (why there is no log, the preflight's log size,
the error of a log that does not open) print that path bare, so a folder with a space in its name kept its end:
`<path> Roe/1-bit-bridge.log`. `bundleText` now takes the log's own path out first, whole, and the download's error
goes through it too. `TestTheRedactedTextHidesALogsPathWithASpace` was red on 382672ab in every redacted line it
reads and green on a download that is not asked to redact. Any other bare path with a space keeps its end, as
`redactLogLine` says.
