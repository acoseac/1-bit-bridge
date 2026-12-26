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
  does not begin with a time, or ends inside its level, is no record; a time that does not parse leaves the
  record its level. One file may hold both forms, and a banner goes by the record before it, whichever it is.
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
