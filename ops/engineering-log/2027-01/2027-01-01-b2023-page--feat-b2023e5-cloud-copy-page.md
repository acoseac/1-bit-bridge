## 2027-01-01 — B2023, the sending bridge: the console's page for it

The console has a page for all of it now: `/cloud`, "1-bit Cloud". Somebody signs in there, chooses music, sees what a
copy would take, starts it and follows it. What the page needs of the bridge was there already. Its switch is a row in
Settings, off by default.

*Corrected with B2059, later the same day:* that switch has left Settings, and all of this is there unless somebody turns it
off (`2027-01-01-b2059--feat-b2059a1-cloud-on-by-default.md`). What is said below of the switch is how it was. The tests that
went with it are named here without their first word, `…Name`. Two of those have a successor:
`…TheCloudPageAndItsEntry` is `TestWhereCloudCopyIsShown`, and `…TheLinksBetweenTheCloudPageAndTheSettings` is
`TestAnAddressThatNamesAPlaceInTheSettings`.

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
  back by itself. One save that turns the update checks off and this switch on is asked about the trial there all the
  same, which refuses more than is said here, and never less.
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
`internal/admin/testdata/cloud_harness.mjs` has 30 scenarios with 1,131 checks, 24 with 1,009 before round 2.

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
| the menu lists it on a demo bridge, a hosted one, or at the home-network address | `…TheCloudPageAndItsEntry` |
| off writes `enabled: false` | `…ASaveOfTheCloudCopySwitch` and `…TheConsolesSaveOfTheCloudCopySwitch` |
| a hosted bridge saves the switch | `…TheCloudCopyRowOnTheSettingsPage` and others |
| a hosted bridge starts with it | `TestAHostedBridgeStartsNoCopyToOneBitCloud` |
| an on is saved while the version is on trial | `…TheConsolesOnOfTheCloudCopyWaitsForTheTrialsEnd` |
| an on is decided without the install marker's lock | `…TheConsolesOnOfTheCloudCopyWaitsForTheInstallMarkersLock` |
| files are listed for a request that names no plan, or another | `TestThePagesOfAGroup` and `TestThePagesOfACopy` |
| whatever plan is ready is started | `TestTheConsoleCopiesAPlan` and `TestWhatAPressOnACopyIsRefusedFor` |

Then about 400 smaller breaks of the page's script were made, one at a time, and a test failed for each in the end. What
none had noticed at first led to more checks, to lines that nothing needed, and to one fault: a list of files that was
opened and closed again at once stayed empty for good.

### Round 2: what the review found

- **An old Settings window turned copying on again.** The form sent the switch with every save. One window turned it off,
  a window from before that renamed the library, and with that save the switch was on again: after the restart, a copy
  that had been interrupted went on. The switch goes out now only where its box is not as the page was given it or last
  saved it.
- **After a save of it that got no answer, the page asks the bridge how the switch stands.** The number of backups, in the
  same form, is sent again then, whatever its box says. Here that would be the fault above once more: an on that was
  written, and that another window has turned off since, would come back with the next save. So the page reads the
  settings, and takes the answer for the box and for what the next save compares it with. Where that gets no answer
  either, the box is held, which keeps it out of every save, and the page says to load it again.
- **The line on going back to an older version stayed hidden after such a save.** The key may be in `bridge.yaml` by
  then. So the line comes where the settings say on, and where nobody knows. A refusal wrote nothing, and leaves it alone.
- **No press but the start said what it was for.** One window showed a copy that was paused. Another cancelled that one,
  began the next and paused it, and "Resume" in the first resumed that. Pause, Resume and Cancel name the copy now, and
  the plan's Cancel names the plan. The bridge compares the name under its lock, in the turn of the change. The plan does
  not name a copy, since one that was cancelled can be begun again with the same plan, so its start goes with it. Two that
  begin at one reading of the clock get two starts.
- **A plan that came about after a lost answer stayed hidden.** The page went on showing the choice, and asked no more. A
  plan with another id than the one from before the press ends the choice now. The bridge looks the albums up before it
  begins the plan, so the page's next look can come before that: it goes on looking for two minutes. It does not press
  again.
- **"Everything" could leave a library folder out.** The page sent the folders that it was drawn with, and said
  "Everything" also where one had been added since. It sends `"everything": true` now, and the bridge takes its folders as
  they are at the press.
- **A sentence of the bridge held a number of bytes**, "The bytes that it lacks room for: 2000000000." The page writes
  that from `shortBytes`, as a size.
- **The page said "plan" to somebody who had asked for a copy.** What the page shows does without the word now. Routes,
  the JSON and the log keep it. One sentence had said too much as well: of a file that changed here it said "Not copied",
  while the library can have taken it as it was before.
- **The links between the page and Settings ended the music.** A full load ends what the console plays. The console's
  router takes them now. Where an address names a place on the page, it goes there after the swap and gives that place
  the focus, as a full load goes there. An address without one leads to the top as before.
- **"Sign in to the console again" was too small for a finger** on a narrow screen, where it broke over two lines.

Rejected:

- **A look of its own at the library folders for "Everything".** The plan is kept by one look at them
  (`Resolver.Snapshot`). A folder that came between that look and another would be among the plan's folders and not in its
  choice, and the check for changed folders would pass it. So the names come from that same look. No test shows the
  difference: nothing lies between the two at which one could add a folder.
- **Another press by the page after a lost answer.** It could begin a second plan, for nobody knows that the first did not
  arrive.

The tests of this round were run over the code from before it as well. There they failed, but for those that hold what
had to stay as it was, and for each of these a break shows that it can fail. The breaks, each alone and on a copy as
before. Their tests were written down first:

| Break | Test |
|---|---|
| the switch is sent with every save | 21 of the 25 cases of `…TheCloudCopyRowFollowsASave` and `…ACloudCopySwitchWhoseSaveGotNoAnswer` |
| nobody asks after a lost answer | 16 of the 17 cases of the second |
| a refused save counts as a lost one | the two cases of the first in which a save is refused |
| the line does not follow a lost answer | three cases of the second |
| what was saved is not what the next save compares with | nine cases of the two |
| a press on a copy is not compared by its plan | `TestAPressNamesWhatItIsFor`, `TestAPressOnACopyThatWasReplaced` and `TestTwoWindowsOnOneBridge` |
| nor by its start | `TestAPressNamesWhatItIsFor` and two cases of `TestAPressOnACopyThatWasReplaced` |
| two copies that begin at one reading of the clock have one name | one case of `TestAPressOnACopyThatWasReplaced` |
| a cancel of a plan is not compared by its id | `TestAPressNamesWhatItIsFor` and `TestTwoWindowsOnOneBridge` |
| a press that names nothing is taken | `TestAPressNamesWhatItIsFor` |
| the page sends a copy's start as its own clock writes it | `TestEachPressNamesWhatIsDrawn` |
| another plan after a lost answer does not end the choice | `TestAPlanWhosePressGotNoAnswer` |
| the page does not go on looking, or the plan from before the press ends the choice, or a refused press is looked for too (each alone) | the same |
| the address keeps its album once the plan is there | the same and `TestAnAddressThatNamesAnAlbum` |
| "Everything" sends the names that were drawn | `TestEverythingOnAPageFromBeforeALibraryFolder`, `TestTheLibraryFoldersOnTheCloudPage` and `TestTheWholeWayOnTheCloudPage` |
| `"everything": false` is taken, or `true` on a bridge without a library folder | `TestAChoiceThatNamesNothingIsRefused` |
| changed library folders stop no plan | `TestLibraryFoldersChangedOnTheSettingsPage` and `TestEverythingIsTheLibraryFoldersOfThePress` |
| a number stands in the plan's sentence again, or in the copy's | `TestARoomThatIsTooSmallIsNoNumberInASentence` |
| the word is taken out of a name too | `TestWhatIsCalledAPlanStaysSo` |
| a count is written without its separators | the same and `TestWhatTheCloudPageDoesNotKnow` |
| a link between the page and Settings is the browser's again | `…TheLinksBetweenTheCloudPageAndTheSettings` and `…WhereTheCloudPageSendsToInTheSettings` |
| the router stays at the top, leaves the focus there, or takes the skip link's address for a place (each alone) | the first of the two |
| the sign-in link is no larger under a finger | `TestEveryControlTakesAFingerWhereACoarsePointerIs` |

Five of them stayed green at first, and not for want of a test. What reads `static/app.js` from the disk, as the tests of
the Settings form do, is not reached by `go test -overlay`. Those ran in a copy of the tree, with the broken file in it.

`TestEverythingOnAPageFromBeforeALibraryFolder` and `TestTwoWindowsOnOneBridge` ask a running console, as
`TestThePageOnARunningBridge` does. No browser ran in this round either.

### Round 3: the page in a browser

- **The button for the restart was not there.** The page sends people to Settings to restart, and there the button came
  only in the tab that had made the change. The bridge knows that its file and what it runs differ, so it draws the
  button now, and another save on that page does not hide it.
- **The line on going back to an older version stays** where the settings that were read differ from what a lost save had
  sent: that save may still be written.
- **"Nothing is copied yet." is left out** where nothing is to be sent.
- **The pictures found two more faults, which the harness could not see, since it has no layout.** The button came into the
  window and was pushed out again, as the cards of the endpoints and of the certificate came in above it: from 730 to 919
  pixels of 900 within a tenth of a second. The window now stays with it while the page grows, until somebody does
  something there, and for five seconds at most. And where a browser itself goes to the switch, the header of a narrow
  window lay over it. The row keeps a margin now.

This round ran on macOS, and the page in Chrome without a window, on a bridge with made-up data: 17 views, each at 1280
and at 390 pixels, light and dark. The states behind the sign-in were answers put into the page, not a real account.

Each break was made on the committed tree:

| Break | Test |
|---|---|
| the button is hidden though the switch waits | three cases of `…TheRestartThatTheCloudCopySwitchWaitsFor`, two of `…TheRestartButtonAfterASaveOfTheCloudCopySwitch`, and `…TheLinksBetweenTheCloudPageAndTheSettings` |
| it is drawn on a demo bridge, or not for a switch that was turned off (each alone) | the first of these, and for the switch the second too |
| a save hides it, a save that was settled does not show it, or one that never arrived does (each alone) | the second |
| the line goes by what was read alone, never goes again, or says that `bridge.yaml` holds the key where nobody knows that, or the page says "what the bridge has saved" of a change that was lost (each alone) | `…ACloudCopySwitchWhoseSaveGotNoAnswer` |
| the button is not brought into the window, or is not held there, or is held after somebody did something, after the page was left or for ever (each alone) | `…TheLinksBetweenTheCloudPageAndTheSettings` |
| the switch keeps less room than the header takes | `…TheSwitchStandsClearOfTheHeader` |
| "Nothing is copied yet." stands there again, or leaves its space behind | `TestWhatIsSaidWhereNothingIsToBeSent` |
