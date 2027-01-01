## 2027-01-01 — B2059: copying to 1-bit Cloud is on without a switch, and never where it doesn't belong

The console's page "1-bit Cloud" is there from the start now, on a bridge that somebody runs at home. Its switch in Settings,
which no release has had, is gone. Nothing happened before a press anyway, and "Sign out" is the off that a person needs.

That makes one question the important one: where must this never run? A bridge that is somebody's library in 1-bit Cloud
would copy that library into itself. So the decision came first, in a commit of its own, and the new default after it.

### Where it runs

`Config.CloudCopyOffered` answers that from the settings alone. Serve asks it once, as it starts, before it touches anything
of the feature, and hands the console the job or the reason there is none.

- **Never**, whatever the file or the variable says: a demo bridge; one with any managed control, a name that this release
  doesn't know included; one where this setting is managed; a hosted tenant; one with direct media; a mirror; one that takes
  uploads from other bridges.
- **Only where somebody wrote an on:** a bridge with any other managed setting.
- **Otherwise it is on**, unless the file or the variable says no. A console for the internet and uploads in the console
  don't count.

Until now two places asked, serve and the console, and both looked at the switch, the demo flag and the one managed setting
alone. A hosted tenant, a mirror, a receiver, a bridge with direct media and one with any other control did start the job
where the file said on. Only the default kept them from it.

The menu lists the page where it has something to offer, and nowhere else. Whoever opens the address all the same reads in
one sentence why. The routes answer 404 with that sentence, and the home-network socket's 403 still comes before it.

### On without a word

- **`cloudCopy.enabled` is a `*bool` now.** Absent is on, and no load fills that in. A save would write it into the file, and
  0.2.4 doesn't start with a file that holds the key, on or off.
- **The variable reads as those of the opt-outs do.** What is neither on nor off is off, with a warning that names the
  variable. Passed over, as it was before, a typing mistake would turn on what somebody meant to turn off.
- **Both written values stay in the file as they are**, whoever saves it.
- **Comparing and copying had to follow the pointer.** `KeepFiledSwitches` compared two structs with `==`. With a pointer in
  them that compares addresses, which a clone never shares, and a command would have written its shell's variable into the
  file.
- **`bridge init --force` lost a written switch**, since it reads the old file by a struct of its own. It keeps the switch
  now, lists it among what it kept, and names one that it cannot read.

### What left Settings

The row with its texts, its save under the install marker's lock, the refusal of an on while a version is on trial, the line
on going back to an older version, and the restart button that a waiting switch drew. The lock, its order and its refusals
stay for the switch of the update check, which they were made for.

A console window from before the update still sends `cloudCopyEnabled` with what it saves. The PATCH has no such field, so it
passes over it and saves the rest. The `restart` control still implies the name, and `deployment.managedSettings` may still
list it.

### What was rejected

- **Its path in `switchEnvPaths`**, where the three opt-outs are. That set also decides how a save writes a switch, an on as
  no key. And what compares the file with the settings in effect takes no key and a written on of that set for the same, so
  the console's next save would drop an on that somebody had added by hand. As it is, the console says after such an edit
  that it takes effect when the bridge next starts, also where nothing changes.
- **Writing the on into the file at the first start.** The file would say what runs, and 0.2.4 would not start with it.
- **Refusing an old window's save.** It would lose the other change, for a field that does nothing.
- **Asking the live settings in the console.** After an edit of the file the page, the menu and the routes would disagree.

### How it was checked

On the code from before, through the program's own path: serve started the job on six of the nine bridges that must never have
it, and said nothing in the log on a demo bridge. Each writer of the settings lost a written off, and `bridge init --force` a
written on too. With nothing written, the routes answered 404.

No test here may reach the account service, whose address is a constant, under a break either. So
`TestWhereCloudCopyRuns` hands serve's function a start that records the call and begins nothing.
`TestNothingIsAskedOfOneBitCloudBeforeAPress` runs serve whole, in a process of its own, and counts at a proxy that lets
nothing out: no request and no file until a press, then one request. A start with an unfinished sign-out comes last and does
ask, which shows that the count would see it.

Each break was made alone, through `go test -overlay`, and what it should turn red was written down first:

| Break | What failed |
|---|---|
| the mirror is off the never list | that bridge alone, in `TestWhereCloudCopyRuns`, `TestAHostedBridgeStartsNoCopyToOneBitCloud`, `TestWhereCloudCopyIsShown` and `TestWhereCloudCopyIsOffered` |
| a control that this release doesn't know is let through | that bridge alone, in the same four |
| the job starts before the decision | the 41 bridges of `TestWhereCloudCopyRuns` that must not have it, and all nine of `TestAHostedBridgeStartsNoCopyToOneBitCloud` |
| another managed setting no longer asks for a written on | that bridge alone, in the first, the third and the fourth |
| a save drops a written off | 27 cases of `TestCloudCopySurvivesEverySave`, 4 of `TestARewriteKeepsTheCloudCopySwitch`, and the two tests of a save in `internal/config` |
| the path is in `switchEnvPaths` | 16 cases of `TestCloudCopySurvivesEverySave`, and `TestAConsoleSaveKeepsTheFilesOwnCloudCopySwitch` |
| a command does not keep the file's own switch, or compares the pointers (each alone) | 18 cases of `TestCloudCopySurvivesEverySave`, `TestACLIWritersSaveKeepsTheFilesOwnCloudCopySwitch` and `TestNoCLIWriterWritesTheOptOutsFromItsEnvironment` |
| `bridge init --force` leaves the switch out | 6 cases of `TestARewriteKeepsTheCloudCopySwitch` and 6 of `TestCloudCopySurvivesEverySave` |
| a clone shares the pointer | `TestConfigCloneIsDeep` |
| a variable that does not read counts as not set | 48 cases of `TestTheCloudCopySwitchComesFromTheConfig`, one of `TestWhereCloudCopyRuns` and one of `TestServeOffersTheCloudSignInOnlyWhereItsSwitchIsOn` |
| the PATCH takes the field again | all six bridges of `TestNoCloudCopySetting`; the two whose control plane decides the switch refuse the whole save |
| the routes say 404 before the home network's 403 | 13 bridges of `TestWhereCloudCopyIsShown`, `TestTheCloudPageGoesByTheBridgesStart` and `TestTheHomeNetworkIsOfferedNoCloudSignIn` |
| serve signs in by itself, saves its settings, or leaves a file of the feature (each alone) | `TestNothingIsAskedOfOneBitCloudBeforeAPress` |

Two of the 16 had not been foreseen: they have no variable at all. There it is the on added by hand that the next save drops,
which is the second reason above.

No browser ran, and nothing on Windows or macOS but the compiler. The sentences on the page are held by tests, and how they
look was not.
