## 2027-01-01 — B2023, the sending bridge: the console's page for it

The console has a page for all of it now: `/cloud`, "1-bit Cloud". Somebody signs in there, chooses music, sees what a
copy would take, starts it and follows it. What the page needs of the bridge was there already. Its switch is a row in
Settings, off by default.

Whoever reads the page has a bridge at home, and no idea of plans or receipts. There were three hazards. What the page
starts adds files to a library elsewhere, and cannot be called back. Somebody reads "Copied", and deletes the only good
copy at home. And some of the words on the page come from another server, or from the names of files.

### What the page rests on

- **The start sends the id of the plan whose figures are drawn.** The button gets that id in the step that writes the
  figures above it. Where the plan is another one by then, or holds no more, the bridge refuses. The page then shows what
  there is now, says so, and starts nothing.
- **The page has no words of its own for a state, an outcome or a reason.** It shows the bridge's. "Copied" stands there
  only where the bridge says it, and beside each file the time at which it was said. A state that this page does not know
  is shown by the bridge's words alone.
- **It keeps nothing but what is being chosen.** Three requests say how the sign-in, the plan and the copy stand, so a
  reload, a second window and another day show the same. The sign-in is read last: a sign-out takes the plan and the copy
  with it, and whoever finds them gone then finds it gone too.
- **An older answer never counts.** Each reading and each press has a number, and only the newest one's answer is drawn.
  While a press is out nothing is read.
- **One press sends one request.** Every button is held until its answer is there. Where none comes, the page says so and
  reads how things stand. It never presses a second time by itself.
- **A start button that has just come up is held for 0.6 seconds.** A plan becomes ready while somebody looks on, and its
  button comes up where "Cancel" stood a moment before.
- **Names are text**, and each keeps its direction to itself (`bdi`).
- **It asks again only where something changes by itself**: every two seconds, or every 15 while a copy waits or is
  paused, and not while nobody sees the page. The three requests ask nothing outside the bridge.

### What the routes lacked for it

- **The first request for a list of files named no plan, and no answer said whose files it holds.** Somebody looked at the
  figures of one plan, and could have been shown the files of the next. Both lists now need `plan`, and repeat it.
- **`ending` does not say whether "Forget this sign-in" would be taken.** The state stands on until the disk has the end
  that the service confirmed. The status says it now (`mayForget`).
- The refusal of a bridge without the feature names a third cause now, beside the switch and a demo bridge: a control plane
  that decides the switch.

### The switch

- **Turned off, it takes the key out of `bridge.yaml`.** A release from before the key does not start with a file that
  holds it, whatever its value. So what the row says about going back to one goes by the file, and not by what is in
  effect: the environment can say no over a file that says yes.
- **Turning it on is refused while the version that runs is on trial after its install.** A version that keeps crashing
  then is put back to the one before by the bridge itself, and one from before the key would not start with it. Which
  version stands by is not asked. Turning it off is never refused.
- **A hosted bridge neither offers it nor runs it.** Such a bridge can be a library in 1-bit Cloud itself, and would be
  copied into itself. The setting belongs to the control over its restarts, and serve starts nothing of it there, whatever
  the file or the environment says.

### What was rejected

- **Asking whether the version is on trial before the save, and no more.** The trial of a version can begin while it runs:
  the console's Roll back puts the older program in its place, and `bridge update` of that one installs this version again.
  So the question is asked under the install marker's lock, which is kept until the save is through, as for an off of the
  update checks. Where the filesystem keeps no locks, both saves go through unasked: on such a disk nothing puts a version
  back by itself.
- **How things stand in the page's own HTML.** It saves a request, and is a second source that is old once it is drawn.
- **Showing the last ready plan beside a newer one that was stopped** (`before`). Somebody would start what they had just
  replaced.
- **Reading all albums to choose from.** A library can have thousands. They come 60 at a time, as somebody asks for them.
- **A check in the console, beside the package's, that a list of files names its plan.** With one of the two taken out no
  test failed. One check in one place is one that a test can hold.

### How it was checked

The page runs under Node, with nothing installed for it. `internal/admin/testdata/console_tab.mjs` is a browser's tab as
far as this console needs one: a document, events, the focus, a clock that the test moves and a network that it answers.
The console's pages and scripts run in it whole, as the console serves them. What its parser makes of the pages is compared
with `golang.org/x/net/html`, and each scripted answer is held against the Go types that the routes encode, so no script
answers with a member that the bridge does not have, or without one that it always sends.
`internal/admin/testdata/cloud_harness.mjs` has 24 scenarios with 1,009 checks.

`TestThePageOnARunningBridge` has the page's own code press the buttons of a running console, with the real job behind it
and the real receiver over TLS: a sign-out, a sign-in, a plan, and the copy of it to its end.

No browser ran here. What the page looks like, in the dark, on a narrow screen and under a finger, was checked at the
source alone. Nothing ran on Windows or macOS either. A copy of the tree with the line ends of a checkout on Windows was
tried here, and found one fault of the harness: its parser kept a carriage return that a browser's drops. One page of the
comparison has such line ends now, on every host.

Each break below was made alone, on a copy built in through `go test -overlay`, and its test failed:

| Break | Test |
|---|---|
| the newest plan's id is sent in place of the drawn one | `TestTheStartSendsThePlanThatIsDrawn` and three more |
| two presses go through | `TestTwoFastPressesSendOneRequest` |
| an old answer is taken over a new one | `TestAnOlderAnswerNeverReplacesANewerOne` |
| a name, or the bridge's words, are drawn as markup | `TestNamesOnTheCloudPageAreText` |
| the files are asked for without the plan, or without the copy's | `TestAListOfFilesNamesItsPlan` and others |
| the start can be pressed while the room is short | `TestTheCloudPageDrawsEveryStateOfThePlan` and two more |
| `there-not-compared` counts among the files to send | `TestTheCloudPageDrawsEveryStateOfThePlan` and four more |
| each count is read aloud | `TestWhatTheCloudPageReadsAloud` |
| the clock runs on after the page was left | `TestLeavingTheCloudPageAndComingBack` |
| nothing is asked again in `asking` | `TestTheCloudPageAsksAgainByItself` and three more |
| the page asks on while it is hidden | `TestTheCloudPageAsksAgainByItself` and one more |
| the menu lists it on a demo bridge, a hosted one, or at the home-network address | `TestTheCloudPageAndItsEntry` |
| off writes `enabled: false` | `TestASaveOfTheCloudCopySwitch` and `TestTheConsolesSaveOfTheCloudCopySwitch` |
| a hosted bridge saves the switch | `TestTheCloudCopyRowOnTheSettingsPage` and others |
| a hosted bridge starts with it | `TestAHostedBridgeStartsNoCopyToOneBitCloud` |
| an on is saved while the version is on trial | `TestTheConsolesOnOfTheCloudCopyWaitsForTheTrialsEnd` |
| an on is decided without the install marker's lock | `TestTheConsolesOnOfTheCloudCopyWaitsForTheInstallMarkersLock` |
| files are listed for a request that names no plan, or another | `TestThePagesOfAGroup` and `TestThePagesOfACopy` |
| whatever plan is ready is started | `TestTheConsoleCopiesAPlan` and `TestWhatAPressOnACopyIsRefusedFor` |

Then about 400 smaller breaks of the page's script were made, one at a time, and a test failed for each in the end. What
none had noticed at first led to more checks, to lines that nothing needed, and to one fault: a list of files that was
opened and closed again at once stayed empty for good.
