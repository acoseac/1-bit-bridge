## 2026-12-28 — B1824: a key AcoustID refuses marks no song as unmatched

Somebody switches fingerprinting on and saves a wrong AcoustID key. The Jobs page said "500 examined · 0 identified" and
nothing about the key, and once the key was put right those songs were passed over. The rule is in
`ops/History-rules-enrichment.md`, under "A key AcoustID refuses says nothing about the song".

### On 99bbc566, which this builds on

- **A refused key was kept as "no match".** The sweep keeps an empty outcome in memory for every lookup error that
  waiting does not cure, and a refused key is one. A later pass skips a song the memory answers, so the pass with the
  right key found no song to look up. That lasted until the bridge restarted or Retry missing was pressed.
- **The pass went on after the first refusal.** One over five songs read and asked about all five, and logged a warning
  for each.
- By its server's source, AcoustID answers a wrong application key with code 4, a wrong user key with code 6 and a
  missing user key with code 21, each as an HTTP 400. Its service page says that from 1 January 2027 a lookup without a
  user's key is refused. The bridge sends none yet (backlog B1972).

### Settled

- **A question of its own, `acoustid.KeyRefusal`, beside `IsTransient`.** It goes by type, code and status: the three
  codes, under an error status or HTTP 200, and a 401 or a 403 whatever the body says. A rate limit, an HTTP 429 and a
  5xx are never a refused key, since they pass on their own. The message's words decide nothing.
- **The first refusal ends the pass.** Every further song would be read and refused too, four times a day for as long as
  the key is wrong, and on a network mount each read is a whole download.
- **The workers run on a context of their own.** Had the pass's own been cancelled, the sweep would have forgotten what
  it had matched before the refusal and recorded nothing.
- **A match that comes back once the pass has gone is forgotten.** A stopped pass waits 30 seconds for its workers.
  Until now only a shutdown or the enrichment switch stopped one: the first takes the memory with it, and the second
  refuses the late answer. A refused key stops a pass on a bridge that goes on running.
- **One warning a pass, in the bridge's own words.** The error's text carries the answer's body, which could repeat the
  key or the URL.
- **The Jobs page shows a sentence in place of the counts**, which would read as songs nobody knows. For a reason the
  page does not know it shows the sentence for a wrong key.
- **Saving a key clears nothing and starts no pass.** Nothing was wrongly kept, and clearing would throw true answers
  away.
- **`RateLimitError.Unwrap` takes a nil receiver.** `errors.As` hands it one while it looks for another type, and that
  was a panic. `IsTransient` therefore answers yes for a typed nil `*RateLimitError`, where it panicked; its own text
  did not change.

### Tests

Twelve new ones. A first commit holds nine of them alone. On 99bbc566's code these were red:

- `TestARefusedKeyMarksNoSongAsUnmatched`, all six cases: HTTP 400 with code 4, 6 and 21, HTTP 200 with code 4, a bare
  401 and a bare 403;
- `TestTheFirstRefusalOfTheKeyEndsThePass`, with one worker and with three;
- `TestARefusedKeyStopsWhatIsUnderWay`, all three: a decode, a lookup on the wire and one already answered;
- `TestAPassTheKeyEndedKeepsWhatItHadLearnt`, after a match and after a clean "no match";
- `TestARefusedKeyIsLoggedOnceWithoutTheKeyOrTheURL` and `TestTheJobsCardSaysTheKeyWasRefusedUntilACleanPass`;
- in `internal/admin`, `TestTheFingerprintCardSaysWhenTheKeyWasRefused`, and
  `TestASweepSendsKeyRefusedOnlyWhenTheKeyWasRefused` in two of its three cases.

`TestOnlyARefusedKeyEndsAPass` was green there in its nine cases, the answers that have to stay as they are.

Three came with the fix, since they do not compile without it: `TestKeyRefusalTellsARefusedKeyFromEveryOtherAnswer`,
31 answers through the real client; `TestKeyRefusalOfAnErrorThatCarriesNoAnswer`, eleven errors; both ask about each
error once more wrapped; and `TestAWorkerThePassGaveUpOnKeepsNoMatch`, on synctest's clock.

One older test changed: `TestSweeperRateLimitStallsTheWholePool` hands `fingerprintOne` a nil for the argument it
gained.

### Controls

Thirteen, each one change to a copy of the committed files that go's `-overlay` put in their place, so the tree never
held one. Their red cases were written down before the first ran. Each turned those red and no other; for one I had
named the test, where its case is the red one. The number of red cases:

- the refused key kept in memory again: 16;
- the body of an error status not read: 19;
- every HTTP 400 taken for a refused key: 8;
- not left out of `KeyRefusal`: an answer with a Retry-After 3, HTTP 429 1, a 5xx 2, all in its own table, since the
  sweep asks `IsTransient` first;
- the error itself in the warning: 1;
- the pass not ended: 6;
- the pass's own context cancelled: 15, since such a pass records nothing at all; cancelled just before the re-queue: 2;
- a match kept that comes once the pass has gone: 1;
- the field sent when it is empty: 1;
- code 21 recorded as a wrong key: 2.

### Checks

On go1.27.5, linux/amd64, with the release tags and `-race`: every test of `cmd/bridge` (2,055 pass; 9 skip, for want of
root, of sox, of a volume that folds case, or of ports handed out in order) and of `internal/admin` (1,588 pass; 1 skip,
for want of such a volume), both in parallel processes, each test once; of `internal/acoustid` (71 pass; 2 skip, one for
want of fpcalc and one that asks the real service) and of `internal/doctor`; and the twelve new tests ten times over. No
failure and no race. `go vet ./...`, `go vet` of `cmd/bridge` and `internal/acoustid` for Windows, gofmt, `make
build-all` and `make docs-check` are clean. The other packages' tests were not run.

### After the review

Four faults of the first round, each red first in a commit of its own, then corrected:

- **A refusal longer than 512 bytes passed for an ordinary error.** `get` kept the first 512 bytes of an error status's
  body and `KeyRefusal` read the code out of those, so the song was kept as unmatched and the text, which can repeat the
  key, was logged. The code is now read from up to 64 KiB, and the key is taken out before the text is cut.
- **An error under HTTP 200 repeated its message as it came.** The key is taken out of that too.
- **A late worker could drop a newer pass's match.** It put its own match in memory first and forgot the song when it
  found its pass gone. Now `fingerprintAll` keeps a match, under the lock that says whether the pass still takes one.
- **A rate limit was lost when another worker's refusal ended the pass.** It is noted before anything else is asked.

The warning for a worker that does not come back no longer speaks of a shutdown, since a refused key stops a pass too.
Three controls, each red where it should be and nowhere else: a match kept although the pass has gone 2, the key left in
the text 2, the code read from the cut text 2. Those tests ran on go1.27.5, darwin/arm64.

Left as they are: a clean "no match" that meets another worker's refusal at that moment is remembered until a restart
only, which costs one more read; and where re-queueing fails in the same pass, the page keeps the pass before it, while
the log has both lines.

### Not verified

AcoustID was not asked. The Jobs page was not opened in a browser; its script ran under node. No test ran on
Windows, and on macOS only those named under "After the review".
