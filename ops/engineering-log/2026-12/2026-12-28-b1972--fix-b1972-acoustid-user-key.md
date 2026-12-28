## 2026-12-28 — B1972: an AcoustID user key beside the application key

From 1 January 2027 AcoustID refuses a lookup that has no user key. The bridge sent none and had no place for one, so
from that day no song would have been identified by its sound. What a refused key does is in
`ops/History-rules-enrichment.md`, under "A key AcoustID refuses says nothing about the song", corrected here for two
keys.

### What AcoustID says

By its service page, https://acoustid.org/webservice, and its server's source, both read on 2026-12-28:

- The application key names the program that asks, the user key the person, who copies it from
  https://acoustid.org/api-key. Both are free.
- Both may come as headers, `Acoustid-App-Key` and `Acoustid-User-Key`, which win over the URL's `client` and `user`. A
  probe the same day confirmed that the first is read.
- A user key that is sent is checked today already, and a wrong one gets code 6. A missing one is accepted until
  1 January 2027, and gets an HTTP 400 with code 21 from then on.

### On bd98a131, which this builds on

- A lookup carried the application key in its URL, as `client`, and nothing for a user.
- No setting, variable or flag took a user key, and a `bridge.yaml` that holds one does not load. 0.2.4 and older stay
  that way: whoever goes back to one of them takes `fingerprint.userKey` out first. 0.2.5 has no list of its new
  settings yet; this one belongs on it.
- `bridge fingerprint` took an application key of blanks alone for a key.

### Settled

- **Both keys go as headers, and neither in the URL.** Without a user key its header is not there at all, since AcoustID
  checks one that is.
- **One provider gives both keys as one value, asked once by each lookup** (`acoustid.Keys`, `WithLiveKeys`). Serve's,
  `liveAcoustIDKeys`, reads the live config once. With a provider for each key, a save between the two reads would pair
  an old key with a new one.
- **Whether a lookup needs a user key is AcoustID's to say.** The bridge refuses none for want of one, and nothing looks
  at the calendar. An empty application key still ends the lookup before it is sent.
- **A key that holds a character no header can carry is not sent.** A file or a variable can hold a line break inside a
  key. net/http refuses such a request in an error that reads as one that lasts, and the sweep would have kept that for
  the song. The lookup now ends as one with a refused key does, and the reason names the key.
- **Code 6 has a value of its own for the Jobs page, `user_key_invalid`,** beside B1824's `invalid` and
  `user_key_required`, so each sentence names the key to add or to check. The one for a missing user key said that this
  version can't send it; it now says where to add it.
- **A missing user key keeps nothing off.** The gate opens without one, and a save reads "live". The doctor warns,
  whatever the date, and the chip beside the switch in Settings takes that warning for ok: the chip names what keeps
  fingerprinting off, and this does not.
- **Both keys are taken out of an error's text**, the longer one first where one begins with the other: taken out in the
  other order, the rest of it would stay.
- **The redirect guard is unchanged, and it is now what keeps the keys with AcoustID.** net/http copies such headers
  onto every hop, whatever host it names. It holds back only the few it knows, `Authorization` among them.

### Tests

Twenty-one new ones. A first commit holds thirteen of them alone. On bd98a131's code these were red:

- `TestALookupSendsItsKeysAsHeadersAndNotInItsURL`, in the one case it had then, an application key alone;
- `TestASaveOfAnotherSettingLeavesTheFilesUserKey`, in all three;
- the eight of `internal/admin`, in every case: `TestEachAcoustIDKeyIsSavedByTheSameRules`,
  `TestGETSaysAnAcoustIDKeyIsThereWhereverItComesFrom`, `TestASaveOfBothAcoustIDKeysIsTakenOrRefusedWhole`,
  `TestOneAcoustIDKeyIsManagedWithoutTheOther`, `TestTheConsoleNeverShowsAnAcoustIDKey`,
  `TestTheSettingsPageAsksForEachAcoustIDKey`, `TestTheSettingsFormSendsEachAcoustIDKeyOnce` and
  `TestTheSettingsFormLeavesOutTheAcoustIDKeyTheControlPlaneOwns`;
- `TestBridgeFingerprintSendsBothKeys`, in all five; `TestBridgeFingerprintTakesAKeyOfBlanksForNone`, in two of three;
  `TestBridgeDoctorWarnsOfAMissingAcoustIDUserKey`, in three of seven.

Their other cases were green there: a run with `--no-lookup`, and the doctor with fingerprinting off, without `fpcalc`,
without an application key, and with both keys in the environment.

Eight came with the fix, and all but the last need it to compile: `TestALookupTakesBothItsKeysFromOneReading`,
`TestAKeyNoHeaderCanCarryIsRefusedAndNotSent`, `TestAnErrorAnswerRepeatsNeitherKey`,
`TestTheUserKeyIsItsVariablesElseTheFiles`, `TestServesLookupsTakeBothKeysFromOneReadOfTheSettings`,
`TestTheNextPassUsesTheKeySavedInTheConsole`, `TestAnApplicationKeyAloneFindsTheSongWhereAcoustIDTakesIt` and
`TestBridgeFingerprintSendsNoKeyAHeaderCannotCarry`.

Older ones changed where what they hold did:

- in `internal/acoustid`, `TestLookupRequestsItsMetadata` no longer asks for `client`, `TestLookupRedirectGuard` asks
  for both keys on a hop within AcoustID's own host, `TestLookupReadsTheLiveKeyOnce` and
  `TestLookupRefusesAnEmptyLiveKey` give the client a pair, and the control over the real service sends
  `ACOUSTID_USER_KEY` too;
- `TestARefusedKeyMarksNoSongAsUnmatched` wants `user_key_invalid` for code 6, and
  `TestTheFingerprintCardSaysWhenTheKeyWasRefused` the three sentences;
- `TestCheckFingerprintToolchain` and `TestTheFingerprintChipReadsTheGateNotTheSwitch` have the doctor's warning;
- the harness that runs the real Settings form reports the whole body sent and every box, and runs the page's own hiding
  of managed fields where it stubbed it.

### Controls

Nine, each a change to one file. The Go ones went in through go's `-overlay`; the one in `app.js` stood in the tree for
its run and was put back. Their red cases were written down first. The number of red cases:

- `client` back in the URL: 4;
- the config read twice in one call of the provider: 1;
- a key with a line break sent anyway: 6;
- a missing user key refused here: 86, 80 of them in older tests, whose client has an application key alone;
- the stored user key in the answer to `GET /api/settings`: 7;
- the form not sending the new field: 6, one more than written down, an older guard over the same field,
  `TestEverySettingsFieldIsMappedIntoThePatchPayload`;
- code 6 treated as code 4: 4;
- the user key left in an error's text: 13, three more than written down: `bridge fingerprint` prints that text, and
  `TestBridgeFingerprintSendsBothKeys` searches it for both keys;
- the shorter key taken out of it first: 4.

### Checks

On go1.27.5, linux/amd64, with the release tags, before this entry was written. With `-race`: every test of `cmd/bridge`
(2,080 pass; 9 skip, for want of root, of sox, of a volume that folds case, or of ports handed out in order) and of
`internal/admin` (1,605 pass; 1 skip, for want of such a volume), both in parallel processes, each test once; all of
`internal/acoustid`, `internal/config`, `internal/doctor` and `internal/enrich`; and the new tests ten times over.
Without it, once, every other package. No failure and no race. `make fmt`, `go vet ./...`, `go vet` of `cmd/bridge` and
`internal/acoustid` for Windows, `make build-all` and `make docs-check` are clean.

### After review

Three faults around the two boxes, each red in its test before its fix:

- the settings form had no method, so a browser that sent it before the page's script ran would have put both keys in
  the address. It posts now, as the login form does (`TestTheSettingsPageAsksForEachAcoustIDKey`);
- a save that ended cleared whatever stood in a key's box, a key corrected while it was out as well. It clears the key it
  sent (`TestTheSettingsFormSendsEachAcoustIDKeyOnce`, a new case);
- the Jobs card's sentence for a wrong application key said "the AcoustID key", of which there are two now
  (`TestTheFingerprintCardSaysWhenTheKeyWasRefused`).

`TestTheConsoleNeverShowsAnAcoustIDKey` no longer asks for `/api/doctor` and `/api/jobs`: the test's server has neither
the doctor nor the fingerprint card, so those answers were empty.

Left as it is: a key with a control character is taken by a save and refused at the lookup, by name, and the log and the
Jobs card say AcoustID refused it, though the bridge did not send it. No key AcoustID gives out has one.

### Not verified

AcoustID was not asked, with a user key or without. No browser opened Settings or the Jobs page: their script ran under
node, and the hiding of one managed field ran there over a stand-in for the page. The Linux host the tests ran on has no
`fpcalc`, so three cases of `TestCheckFingerprintToolchain` skip there, the warning's among them;
`TestBridgeDoctorWarnsOfAMissingAcoustIDUserKey` asks for the same warning over a stand-in. No test ran on Windows or
macOS.
