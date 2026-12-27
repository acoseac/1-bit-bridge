## 2026-12-27 — B1849, B1843, B1850: three small faults of the console

### B1849: Settings saves with any `backup.keep`, and leaves it alone

`config.Validate` takes every whole number for `backup.keep`, and a negative one keeps every snapshot. The Settings page
gave the field a minimum of 1 and a maximum of 365. With -1 or 366 in the file the browser refused the whole form,
whatever setting was changed, and said nothing where another tab was the one shown. Somebody who typed 7 to get past it
turned the deletion of old snapshots on. So did a save of any other setting on a page opened before the count was set to
-1 elsewhere, since every save sent the number the page had opened with.

- **Neither the page nor the Backups tray bounds the count.** The server's validation is the only one, and the hint of
  each says what 0 and a negative number mean. The pattern of the quiet hours is gone too: it refused `23:00 - 06:00`,
  which `config.ParseQuietHours` takes. What the server refuses, the page still shows as the save's answer.
- **The form sends the count only where its text is not the input's `defaultValue`**: the number the page was drawn
  with, or the text of the last save that landed, which the submit handler puts there. A save of another setting then
  neither changes the count nor rounds one past 2^53. The text saved is the one the request took, since the box may have
  been typed in before the answer; and a save that fails moves nothing, so the next one sends the count again. Round 2
  found where this lost a choice (below).
- **Only this field.** The form's other numbers still go out with every save.

### B1843: the caller says which order a list has

Genres come by track count and composers by surname, and only surnames are worth an index of letters. `serveAxis` and
`narrowAxis` guessed which of the two they had: a list whose letters never went down was in letter order. Łukaszewski
sorts after Z and is filed under `#`, which is less than any letter. One such composer took the index away and, with a
source selected, put the composers in the order of their track counts. A genre list whose counts happened to fall in
letter order got an index, and was not sorted again by the counts of the source selected.

`apiPlayerGenres` and `apiPlayerComposers` say it now, and `axisIsAlphabetical` is gone. A library with a name that
starts with a digit and one that sorts after Z has two runs of `#`, in the artists' list too, and the index jumped to
the second. Round 2 joined them (below).

### B1850: a key of the Camelot wheel leaves the music playing

A key of the dashboard's wheel set `location.href`, a full page load, which ended playback in this browser. It calls
`boostNavigate` now, as the button for the trash beside the free space does, and the key's list is swapped in.
`boostNavigate` asks `BOOST_ENABLED` first, since a control's own handler calls it whether the router runs or not. With
`?boost=0` nothing listens for Back, which after a swap put the dashboard's address over the key's list, so there a key
is an ordinary page load.

### Left for a follow-up

- The router takes the links of the two navigations and those with `data-boost` or `data-route`. No link in the text of
  the dashboard, Jobs, Settings and Diagnostics is one: the 23 to other pages of the console, "smart mixes" beside the
  wheel included, and the link at the foot of each tray, are full page loads that end playback in this browser.
- So do the reload after a library folder is added and the one after the pairing dialog is closed on a new token.

### Tests and controls

- `TestTheSettingsFormTakesWhatTheBridgeTakes` renders the page over -1, -2, 366 and 1000 with quiet hours of
  `23:00 - 06:00`, and holds each input to its own attributes, as a browser does before it lets a form go.
- `TestTheSettingsFormSendsTheSnapshotCountOnlyWhereItChanged` and
  `TestASaveOfAnotherSettingLeavesTheSnapshotCountAsItIs` run the shipped submit handler under node over the rendered
  page's inputs. The second puts what it sent through the real PATCH and reads the file again.
- `TestTheBackupsTrayTakesEveryCount` mounts the trays as they ship and reads the input. A tray saves without asking
  its input's bounds, so a test of its save alone is green with the minimum back.
- `TestComposersGoByLetterAndGenresByCount` has a library in which the old guess is wrong of both lists, whole and
  narrowed to a source.
- `TestAKeyOfTheCamelotWheelLeavesTheMusicPlaying` runs the shipped wheel, router and player over the list harness's
  page, by a click and by Enter: the page swapped in with its query, the key's tracks shown, one entry pushed, one Back
  to the dashboard and its wheel, the same audio element playing on and no full page load. With the router off it is one
  ordinary load, as it was before.

On ba26c85e's code each of them was red. Twelve controls, each one change on a clean tree, were red where predicted and
nowhere else among nine tests, those six and three beside them:

- `min="1"`, `max="365"` or the pattern back in the page, and `min: 1` back in the tray;
- the count always sent, which fails two tests, `TestTheSettingsFormSendsTheSnapshotCountOnlyWhereItChanged` and
  `TestASaveOfAnotherSettingLeavesTheSnapshotCountAsItIs`;
- `defaultValue` not moved after a save, moved before the answer, or given the box's text;
- the guess back in `serveAxis` alone, and in `narrowAxis` alone;
- `location.href` back in the wheel, and the look at `BOOST_ENABLED` out of `boostNavigate`.

### Checks

On go1.27.5 and node v22.22.1, linux/amd64, with the release tags: `gofmt -l` lists none of the changed files, and
`go vet ./internal/admin` is clean for Linux, for Windows and for 32-bit Linux. `internal/admin` whole passes under
`-race`, in the four shards CI runs: of 1,486 tests one skips, and six cases of three others, for want of a volume that
opens a folder under another spelling. `internal/config`, `make docs-check` and cmd/bridge's sweeps over the tree pass.
`make test` and `make build-all` were not run, nothing was run on Windows or macOS, and the pages were not looked at in
a browser: the host has none.

### Round 2: three findings of the review

- **A count whose save is unconfirmed is sent again.** The bridge can write a save whose answer the page never hears. A
  page opened at -1 saved 7 and heard nothing; the -1 typed back was the box's `defaultValue`, so the next save left the
  count out and said "Saved." over a file that held 7, by which the next prune deletes. A -1 saved before the 7 was
  answered was left out too. The form now marks a count it has sent, and sends the box's count, whatever its text, until
  the latest save that carried one is settled: by its success, or by the bridge's own refusal (a 4xx with a code), which
  comes before the file is written and puts the mark back as it was. An older save's answer settles nothing. No control
  is disabled and no save waits for another, so two in flight can still reach the server's lock in the other order, as
  they could while every save carried the count.
- **A number that is not plain digits is refused.** A number box takes `1e3`, of which `parseInt` sent the 1, and a
  number past 2^53 was rounded. The form's maximum of 365 had kept `1e3` out of the count until this branch; its other
  number boxes, the retention windows' with their maximum of 36500 among them, and the trays always let it through. The
  form refuses such a text now by the label of its box, and a tray in its own line. What the bridge gave and nobody
  changed passes, whatever it is. A tray's box that the browser cannot read has the value "" and no longer asks for the
  default, as only a blank one does. All six number fields hold whole numbers.
- **The index joins the groups of one letter.** For the composers 123, Bach and Łukaszewski the bridge sends `#`, `B` and
  `#`, and the index kept the last: its `#` counted one name and jumped past 123. The two are one entry now, in every
  list that has an index.

The four new tests were red on the code before the round: `TestACountWhoseSaveIsNotConfirmedIsSentAgain`, nine of whose
twelve sequences were, the other three being guards; `TestTheSettingsFormRefusesANumberThatIsNotPlainDigits`;
`TestATrayRefusesANumberThatIsNotPlainDigits`; and `TestALetterInTwoGroupsIsOneEntryOfTheRail`, over the lists the
bridge answers. Fourteen controls, their failing tests predicted first, failed those and nothing else, among the 60
tests that run or read the form and the trays and the 329 that run the player's modules:

- the mark never set, taken down by any success (in two ways), or left up by a refusal; and a 4xx without a code, a 500
  or an older save's refusal taken for the latest save's own;
- the form's check gone, blind to a count that is unconfirmed, or asked of what the bridge gave; the tray's check gone,
  or blind to `badInput`;
- the `Map` back in `railEntries`, and two buckets kept in a letter's entry.

On this round's code `gofmt -l` lists none of the changed files, `go vet` of `internal/admin` and `internal/api` is
clean for Linux, for Windows and for 32-bit Linux, and both pass whole under `-race`: 1,490 tests, with the skips named
above, and 879.
