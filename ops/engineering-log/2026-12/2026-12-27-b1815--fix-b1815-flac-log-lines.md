## 2026-12-27 — B1815: the FLAC library's note on every frame stays out of the log

While the bridge's own player played a 176.4 kHz FLAC, the log took one Info line per audio frame:
`frame.Frame.parseHeader: The flac library test cases do not yet include any audio files with sample rate 176400. …`.
The library, `github.com/mewkiz/flac` v1.0.14, writes that note to its own authors through the standard `log`
package, for every frame whose header gives 176.4 kHz or 24 kHz by its short code (`frame/frame.go`, lines 467 and 484), and
`slog.SetDefault`, which `logging.Init` calls, sends that package's lines to the bridge's log. With blocks of 4,096
samples that is some 43 lines a second, about 155,000 an hour, and the lines that matter drown in them.

- **`logging.Init` puts a filter around the writer slog leaves on the `log` package** (`flacNoteFilter`). A write
  that begins with the note, up to the rate it names, is dropped and answered as written. The rate is not compared:
  the library may come to say the same of another.
- **Every other write goes on to slog's writer as it came.** One call of the `log` package is one write, so a write
  with a second line in it goes on whole, as that line may be a real one. The library's other line, on a bit depth
  its `Hash` does not take (line 179 of the same file), still reaches the log.
- **The filter is no rate limit and writes nothing in the note's place**: the note tells the bridge's owner nothing.

### What the code showed first

- Everything in the bridge that decodes a FLAC frame by frame runs behind `Init`, which `main` and the Windows
  service call before any subcommand: `bridge serve`'s player, `bridge output play`, `pcm-test` and `dsd-test`. The
  scanner reads a FLAC's metadata blocks and no frame.
- The wrapper changes no record. slog's writer counts stack frames to find a line's source, but only if the `log`
  package's flags asked for a file name before `SetDefault`, and the bridge never sets them.
- Nothing takes the filter out again. No other production code here sets the package's output, flags or prefix. Of
  the packages linked for the six release targets, Tailscale's `logpolicy` and quic-go do, each on a path that
  nothing linked takes.
- The HTTP servers' error logs (`internal/handshakelog`) end in `log.Print`, so they pass the filter and stay.

### Tests and controls

Each test holds the note as a literal of its own, so the filter's text cannot change unseen. On cb6c63c2
`TestInitDropsTheFLACLibrarysNote` and `TestADroppedWriteIsAnsweredInFull` are red, in the text form and in the JSON
form. `TestInitKeepsEveryOtherLine`, for the lines that stay, is green there too, and so is
`TestTheFLACLibraryStillLogsItsNoteForEveryFrame` (`internal/player/decode`): the bridge's decoder reads two frames
at each of the two rates, and the library must log the note for each. That test says when to look at the filter
again: it turns red when an upgrade of the library rewords the note or stops writing it.

Each control was one edit, given to `go test` through `-overlay`, over `internal/logging` and
`internal/player/decode`, and red where predicted and nowhere else:

- the filter not installed: the drop test and the answer's, in both forms;
- every line that contains the note dropped: the note inside a line;
- a dropped write answered with 0: the answer's test;
- a write with a second line dropped too: that case;
- the filter's text one byte shorter: the line that differs from the note only just before its rate;
- the filter's text cut to `frame.Frame.`: that line, and the one on a bit depth;
- the decoder's test given other words, as if the library had changed its own: that test, at both rates.

Not committed: a program with the real `Init` and the bridge's decoder read ten seconds of FLAC at three rates. At
176.4 kHz the log took 431 notes without the filter and none with it, at 24 kHz 59 and none, and at 96 kHz none
either way. Every sample was read, and the one other line it wrote came through each time, as text and as JSON.

### Checks

On go1.27.5, linux/amd64, with the release tags: `gofmt -l` lists none of the three Go files, `go vet` is clean and
`go test -race` passes for `internal/logging`, `internal/handshakelog` and `internal/player/decode`: 141 tests and the
seeds of five fuzz targets. Two more tests skip, as the files they read are not on this host
(`TestALACReferenceCorpus`, `TestPrivateFormatCorpus`). `cmd/bridge`'s sweeps of the default logger, of doc comments
and of cited test names pass, and so does `make docs-check`. `make test` and `make build-all` were not run, nothing
was run on Windows or macOS, and no installed bridge played such a file to a DAC.
