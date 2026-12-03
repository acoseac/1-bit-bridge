## 2026-12-02 — B1106: a switch in the console's Settings for the console on the home network

Branch `feat/b1106-console-lan-switch`, from main a4d77146. Commit 268761fc holds the tests, the
seam they drive and the matrix row, the next commit the switch, its rule and this record.
Commit 04cf665e holds the tests of what that switch got wrong and the seams they drive, the
commit after it the fixes, their rule and "What the first switch got wrong", below.
Commit 33e5acd9 holds the tests of the switch offered only where it is simple and the seams
they drive, the commit after it that switch, its rule and the sections from "The switch
offered only where it is simple" on. Commit 9ed822d5 holds the tests of the switch offered
only where its state is the next start's and their seam, 3f9698e3 that switch, and the commit
after it its rule and the sections from "The findings on 2c1dd320" on; 59037856, f22b22f1 and
3f8f24e0 follow from its controls and a reading of its code, e326883f names the last in the
rule, and the commit after it adds the section on its runs.

### The request

B989 (0.2.4) opens the console on the home network, with no login, only through bridge.yaml's
`adminLANAddress`, `BRIDGE_ADMIN_LAN_ADDRESS` or `bridge init --admin-lan-address`, and its
design set a Settings switch aside (`ops/plan-b989-lan-console-design.md`, §11, alternative 9:
a person at the box has the file). The owner asked for the switch on 2026-12-02: on a headless
box (the Pi) that person has the file only over SSH.

### What the switch is

- **One field of the settings PATCH**, `adminLANAddress` (`settingsPatch`), through the
  holder's turn like every other (`CfgHolder.UpdateChecked`, since the fixes below, for the
  holder's check): the managed-field refusal reaches it by reflection, the
  report says `restart` or `unchanged`, and the matrix in `ops/settings-apply-semantics.md` has
  its row, which `TestMatrixDocMatchesWhatTheHandlerReports` drives. `""` is off: the field is
  `omitempty`, so the save writes no key, the line itself gone, and the doctors'
  `console-lan-rollback` line, which reads the key on disk, goes with it.
- **Who may use it**: a loopback install's request on its own socket, an SSH tunnel to the same
  port included (`consoleLANSwitchable`). Loopback mode has no session to authenticate, and
  public mode, which has one, refuses the key, so the rule is the posture and the socket, never
  a login. The page offers the switch, and `GET /api/settings` carries its `consoleLAN` block,
  only there; the PATCH refuses the field from anywhere else, 403
  `console-lan-loopback-only`, before the lock and the file's turn, so the home-network
  socket's visitor and a public session leave the file's bytes as they were. A managed
  `adminLANAddress` is hidden and refused as every managed field is.
- **The check is init's**: Validate's `validateConsoleLAN`, which calls
  `config.ValidateConsoleLANAddress`, the function `bridge init` checks its flag with. A
  refusal is 400 `validate`, naming the field and never the value. Validate stays a shape
  check, and the file and the flag take any address it takes; the switch's save takes, past
  it, only an address the switch offers in the save's own turn (below, item 4).
- **Restart-bound, both ways.** Serve builds the socket's plan once, from its boot snapshot
  (`consoleLANPlanFor`), and B989 has no live rebind; making one would change the listener's
  lifecycle beyond B989's, which the brief's exit forbids. After an off the socket serves until
  the bridge stops, a page open on it included; after an on it binds at the next start, or
  says `waiting` where the box does not hold the address then, and binds at a later reading
  once it does. The page says a restart applies it, what an open page keeps until then, and,
  read again after each save, what bridge.yaml holds, the address the next start tries and
  what answers until the restart (`Status`, the socket's state among it).
- **The environment.** Where `BRIDGE_ADMIN_LAN_ADDRESS` set the address at the start, the switch
  says so, with the variable's address and what turning it off takes by what bridge.yaml holds
  (`consolelan.SourceWords`, by the file's line), and its save's reason names the variable and
  its address: it sets it again at every start. A save
  of any other setting writes the file's own value, never the variable's (B761's rule,
  `filedEnvValues`); over an empty key that value writes no key, as any console save of B989's
  drops an empty key (the plan's §2.5, item 6).
- **The choices** are the box's addresses that a reading admits as the socket's
  (`consoleLANChoices`): each address goes through the socket's own `consoleLAN.read` (held
  once, on an interface up and running, neither loopback nor point-to-point, with a network),
  `consolelan.Decide` for the platform (macOS holds no IPv6 address), under the hold it gives,
  and the field's check beside the configured admin address. Serve hands the console its
  reading and its Windows table (`admin.Deps.ConsoleLANInterfaces`, `ConsoleLANHostTable`, the
  plan's seams). None, or a box that cannot be read, offers no address and the switch cannot
  be turned on; an address the file holds that is not among them is said as status (`Gone`),
  never a choice, the switch still on, so it can be turned off or moved.
- **Never part of Save.** The switch's controls have no name, so neither FormData nor
  `buildSettingsPayload` sees them, and `wireConsoleLANSwitch` sends a request of its own on a
  deliberate change: the address after a confirmation in the page's words (the URL,
  `consolelan.NoLoginWords`, `consolelan.RollbackWarning`), or the clear. A Save from a tab
  rendered while the switch was on cannot open the console again after another tab closed it.
- **What a save cannot keep**: comments in bridge.yaml, and its mode. Every console save
  marshals the config whole, as it always has (B761's rule refuses re-encoding through a
  `yaml.Node`), and stages it through `os.CreateTemp`, so the file lands 0600 whatever mode it
  had (`internal/config/lock.go:546`). Both are every console save's, which the switch does not
  change; they are left for a later item.

### Red first

Commit 268761fc carries the tests, `admin.Deps.ConsoleLANInterfaces` and a `consoleLANChoices`
that returns none (main's behaviour), and the matrix row. There, `go test ./internal/admin/`
fails by assertion in every new test (`TestTheSwitchIsOfferedOnlyOnALoopbackInstallsOwnSocket`,
`TestALoopbackWriteWithNoSessionOpensAndClosesTheConsoleInTheFile`,
`TestTheHomeNetworkSocketAndAPublicSessionCannotSwitchIt`,
`TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue`,
`TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress`, `TestTheSwitchOffersTheBoxsOwnAddresses`,
`TestTheChoicesAreWhatTheSocketsReadingAdmits`, `TestTheSwitchSaysWhatItOpensBeforeItOpens`,
`TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt`) and in
`TestMatrixDocMatchesWhatTheHandlerReports/adminLANAddress` (the handler reports nothing for the
field), and `go test ./cmd/bridge/` in both serve tests
(`TestTheSettingsSwitchClosesTheConsoleOnTheHomeNetworkAtTheNextStart`: the field's status `""`;
`TestTheSettingsSwitchOpensTheConsoleOnTheHomeNetworkAtTheNextStart`: no switch). Main's
decoder ignored the field: the home-network socket's and the public session's saves answered
200, and each rewrote the file.

### The tests

The admin tests drive `Handler()` with requests stamped as the loopback socket's, an SSH
tunnel's (`Host: localhost:7789`) or the home-network socket's (`testLANPolicy`), and a public
console's signed-in session through `httptest`; configs are loaded as serve's boot read loads
them, the environment included (`writePlayerConfig`). The form-level test renders the page,
reads its settings form as FormData would, and runs the shipped `wireConsoleLANSwitch` and
`buildSettingsPayload` under node against the real handler and file: off, on declined, on,
another address, off, then the stale tab's Save. The serve tests boot the real serve on the
stand-in box of B989's tests, save through the loopback socket, stop and start serve again on
the same admin port, and read both doctors' `console-lan` and `console-lan-rollback` lines
after each save and after each restart.

### The budget

Production lines against a4d77146 (`git diff --numstat` over the Go, the template and app.js,
comments included): +190, −0, of a budget of +200, −20. The fixes, against 9ad35102: +114, −39,
of a budget of +120, −40.

### Runs on the switch's commit, aa143b3a

The commit after it adds this section alone, so these runs are of the code it records.

- **Negative controls**, sixteen, each an exact-once mutation of the committed files, the
  failing tests predicted by name before the run, the bytes put back from memory and the tree
  clean after each; every one went red where predicted: the switch sent by
  `buildSettingsPayload` with its select named (the stale tab's Save opens the console again);
  the PATCH's refusal taken out with the page still gated; the socket's half and the posture's
  half of `consoleLANSwitchable` each taken out; the variable's reason dropped; `restart`
  reported as `live` (the admin tests, the matrix test and both serve tests); the platform's
  rule and the socket's reading each skipped in `consoleLANChoices`; the rollback sentence
  dropped from the warning; the confirmation skipped; off sending the address; the pending line
  without the running URL; serve handing the console no reading; an unreadable box said to
  have lost the address; an unchanged value reported `restart`.
- **The gate** in the build slot: `make fmt` changing nothing, `make vet` and `go vet ./...` for
  windows, darwin and linux/386, `make docs-check`, `make test P=8 TEST_PKGS='-count=1 ./...'`
  with node on PATH (94 packages ok in 2,172 s; cmd/bridge 2,134 s, internal/admin 1,656 s),
  and `make build-all` (38 s).
- **`-race -count=20`** of the console-LAN tests, in parallel lanes: internal/admin's 55 (its
  `console_lan*_test.go` files, this switch's included) in 1,720 s, cmd/bridge's 28 (the B989,
  B1047 and switch tests) as four lanes of five runs, 255 to 265 s each, and
  internal/consolelan whole, internal/config's and internal/doctor's console-LAN tests, all ok.

### What the first switch got wrong

Each item says what 9ad35102 did, the test that fails there by assertion (at 04cf665e, which
carries 9ad35102's behaviour under the seams the tests drive), and the fix, by line.

1. **Under `BRIDGE_ADMIN_LAN_ADDRESS` the page promised what the next start does not do.** It
   said the variable's words for the variable alone, whatever bridge.yaml held, so over a file
   with an address its advice (unset the variable and restart) opened the console at the
   file's address; and an off's message said the console closed at the restart, which the
   variable opens again. The switch now says, by bridge.yaml's line as its bytes hold it
   (`consoleLANFileKey`, `internal/admin/console_lan.go:1089`), what the file holds, the
   address the next start tries and what unsetting the variable does (`:1118-1134`), a line
   that does not read as an address as one the next start refuses without the variable, never
   by its value; the save's reason names the variable and its address (`:1083`,
   `internal/admin/handlers_api.go:2980`); an off's message promises nothing where that reason
   is given (`internal/admin/static/app.js:5294`); and the confirmation asks to have the bridge
   try the address from its next start, never says it will answer there, since the bind can
   still fail (`app.js:5283`). `…TheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo`,
   `…AnInvalidLineTheVariableMasksIsSaidWithoutItsValue` and
   `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`'s case under the variable, the
   three retired with the variable's words ("What the contract removes", below).
2. **The answer was the live value's, which the variable overlays.** A save that left
   bridge.yaml's line as it was could answer `restart`: under the variable B761 writes the
   file's own line back where the save leaves the variable's value (`filedEnvValues`,
   `internal/config/runtime.go:496`), and an off over a file with no line changes nothing. The
   turn's answer is kept, and corrected by what the save committed: the line is read in the
   save's turn and after it, and one as it was answers `unchanged`
   (`handlers_api.go:2986`, `:3629-3631`). `…TheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo`
   saves the variable's address over the file's, starts without the variable, and saves the
   same address twice; `TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress`'s off over a file
   with no line now expects `unchanged`, a change made with the fix, shown red at 04cf665e's
   tree (its two cases whose file holds no line, answered `restart`).
3. **An off answered `unchanged` over another writer's line.** With the bridge started off and
   an address written into the file since, an off compared `""` with the holder's `""`, and
   the holder's merge (B535) kept that writer's address for the next start. An explicit write
   of the line, off or on, is now asked through the holder's own conflict rule with a value no
   address writes (`refuseMerge`, `handlers_api.go:2984-2991`): a line another writer changed
   since the bridge read it is 500 `save-config`, naming the setting and no value, the line
   kept. `TestAnExplicitWriteOverAnotherWritersLineIsRefusedAndLeavesIt` edits the file
   without loading it into the holder.
4. **The save took any address the field's check took**: one the box does not hold, one on a
   tunnel, or any while the box could not be read, each of which opens the console wherever it
   later becomes eligible. The save now takes only an address the switch offers in its own
   turn, the choices read again (the switch's own `Gone`, `handlers_api.go:3617-3622`), 400
   `validate` naming no value; off is always taken. `TestASaveTakesOnlyAnAddressTheSwitchOffers`;
   the matrix test's box now offers its probe address (`internal/admin/settings_matrix_doc_test.go:106`), and the
   rule's "Don't … ask the save whether the box holds the address" is replaced in the fix's
   commit.
5. **Port 0 was a spelling.** The choices were judged beside the default admin address, so an
   install on port 0 offered addresses whose URL ended in `:0`, which the save then refused;
   and the field's check compared the port with `"0"` while Validate reads it as a number, so
   `:00` passed it. One numeric check, `config.PortZero` (`internal/config/console_lan.go:143`),
   is the field's (`:136`) and the page's (`console_lan.go:1141`), and the choices are judged
   beside the configured admin address (`:1108`, `:1168`).
   `TestAPortZeroInstallIsOfferedNothingAndToldWhy`, and `:00` in
   `TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue`.
6. **Windows' choices skipped the strong host table.** The choices dropped the hold
   `consolelan.Decide` gave and read the box with no table, so on Windows they offered
   addresses the restart's hold refuses. They now read it under that hold with serve's table
   (`console_lan.go:1165-1166`, `admin.Deps.ConsoleLANHostTable`,
   `cmd/bridge/main.go:6684-6685`); a table that cannot be read offers what `Decide` admits
   and the page says the bridge checks the hold at its restart (`console_lan.go:1150-1152`).
   `TestWindowsChoicesAreJudgedWithItsTable`, and cmd/bridge's
   `TestServeJudgesTheSwitchsChoicesWithItsOwnTable`, which drives serve's wiring of the table
   and the platform with a Windows stand-in (added after the fix: red at 04cf665e's tree, its
   weak interface's address offered).
7. **A gone address stayed selectable.** The file's address the box no longer offers was a
   selected option, so after an off the page could turn the switch on there again; and with it
   gone and one other offered, the browser selected that one, so picking it fired no change.
   It is now status, never a choice, the choices behind a placeholder
   (`internal/admin/templates/settings.html:634`, `app.js:5278-5279`); with none offered, off
   saves and the switch stays disabled (`app.js:5307`). `TestTheSwitchOffersTheBoxsOwnAddresses`
   and `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`.
8. **Two saves could overlap.** Only the switch was disabled while a save was out: a pick sent
   a second request, each recorded the select's value at its answer, and a failure could put
   back an address never saved. Both controls are disabled while a save is out, and a save that
   lands keeps the address it sent (`app.js:5284-5288`). `TestTheSwitchSavesOneRequestAtATime`.
9. **Equivalent IPv6 spellings.** An address the file spells at length was compared as text with
   the box's short form, so it read as gone and as waiting for a restart. The switch's address
   is netip's form (`console_lan.go:1102-1104`). `TestAnEquivalentSpellingIsTheSameAddress`.
10. **The restart words.** The message pointed at Restart now whatever the page's button said;
    an unsupervised bridge's says Stop now, and then a start (`app.js:5297-5298`).
    `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`'s unsupervised case.
11. **The page's lines after a save.** The pending line, the gone hint and the variable's words
    were rendered once and went stale after a save; the page now reads its words again from the
    bridge after each save (`app.js:5291-5293`), the status in one line
    (`settings.html:641`). `TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt` reads it
    after each save, and `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff` (an
    assertion added after the fix) requires the confirmation after an off under the variable to
    name no address of bridge.yaml's, so the variable's words are the ones read again.
12. **The page's wiring.** The form-level test calls `wireConsoleLANSwitch` and Save's payload
    builder itself; `TestTheSettingsPageWiresTheSwitch` pins the two calls `initSettings`
    makes, and is green at 9ad35102 by design.
13. **The refusal test** now checks that no spelling of a refused value, the address in it
    unmapped included, is named, and that the live config is as it was after each refusal
    (`TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue`).
14. **The first commit's red-first record**: `TestTheSwitchOffersTheBoxsOwnAddresses`' case of a
    held address with the box unreadable, and its assertion that such a page does not say the
    address left the box, first appear in aa143b3a, so that behaviour has control evidence only
    (the control "an unreadable box said to have lost the address", above), not a red run at
    268761fc.

Three assertions were added after the fixes, each shown red by a control in the runs below:
the switch checked with the placeholder still chosen sends nothing and says to choose an
address (`TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`, `app.js:5278-5279`); an
off under the variable promises no closure (the same test, `app.js:5294`); and the
confirmation asks to have the bridge try the address
(`TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt`, `app.js:5283`).

Out of scope, as decided: bridge.yaml's comments and mode, which every console save loses
("What a save cannot keep", above).

### Red first, for the fixes

Commit 04cf665e carries the tests and the seams they drive (`admin.Deps.ConsoleLANHostTable` and
`ConsoleLANGOOS`, `consoleLANChoices` taking the admin address and the table) with 9ad35102's
behaviour. There `go test ./internal/admin/` fails by assertion in fourteen tests:
`…TheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo`,
`…AnInvalidLineTheVariableMasksIsSaidWithoutItsValue` (both retired since),
`TestAnExplicitWriteOverAnotherWritersLineIsRefusedAndLeavesIt`,
`TestASaveTakesOnlyAnAddressTheSwitchOffers`, `TestAPortZeroInstallIsOfferedNothingAndToldWhy`,
`TestWindowsChoicesAreJudgedWithItsTable`, `TestAnEquivalentSpellingIsTheSameAddress`,
`TestTheSwitchSavesOneRequestAtATime`, `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`,
`TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue`, `TestTheSwitchOffersTheBoxsOwnAddresses`,
`TestTheChoicesAreWhatTheSocketsReadingAdmits`, `TestTheSwitchSaysWhatItOpensBeforeItOpens` and
`TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt`; `TestTheSettingsPageWiresTheSwitch`
passes there, and cmd/bridge's console-LAN tests and the source guards pass. The env test's
changed off (item 2) was run at 04cf665e's tree from `git archive`, this test file copied in:
its two cases whose file holds no line fail by assertion, the third passes.

### Runs on the fixes, 9e542a95

The commit after it adds this section alone, so these runs are of the code it records.

- **Negative controls**, thirty, each an exact-once mutation of the committed files, the
  failing tests predicted by name before the run, the bytes put back from memory and the tree
  clean after each; every one went red where predicted and nowhere else, none skipped: the
  variable's words blind to bridge.yaml's line, the next start's address blind to the
  variable, and the reason without its address; the answer left to the turn; the holder's
  conflict not asked; the offered-only check dropped; port 0 read as the spelling `"0"`, the
  page silent on it, and the choices judged beside the default admin address; the Windows
  table dropped from the choices' reading, in the console and through serve, and an unread
  table offering nothing; serve handing the console no table, or no platform; the gone
  address a selected choice again; the select live while a save is out, a landed save keeping
  the page's address, and the switch enabled again with nothing offered; the restart words
  blind to supervision; the status, or the variable's words, not read again after a save, and
  the confirmation without the variable's words; the placeholder sending an off; the address
  compared as the file spells it; the page silent on an unread table, on a gone address, on
  what answers until the restart and on a file with no line; the confirmation saying the
  console opens; and an off under the variable promising the page's end.
- **The gate** in the build slot: `make fmt` changing nothing, `make vet`,
  `GOOS=windows go vet ./internal/admin/ ./cmd/bridge/`, `go vet ./...` for windows, darwin
  and linux/386, `make docs-check`, `make test P=8 TEST_PKGS='-count=1 ./...'` with node on
  PATH (94 packages ok in 2,097 s; cmd/bridge 2,063 s, internal/admin 1,643 s), and
  `make build-all` (33 s).
- **`-race -count=20`** of the tests in the files these fixes touched: internal/admin's 20
  (the switch's two files and the matrix test) as four lanes of five runs, 315 s each,
  cmd/bridge's 5 (the switch's serve tests and the writers' census) in 186 s, and
  internal/config's 9 console-LAN tests, all ok.

### The switch offered only where it is simple

The switch is judged by one function, `consoleLANOfferNow` (`internal/admin/console_lan.go:1114`),
for the page and the save alike, from what the next start reads and never from the holder: the
environment, a variable holding a value as the loader reads one; bridge.yaml read as a file
(`config.ReadFile`, which refuses a named pipe at once) and loaded as that start loads it, its
validation whole (`config.LoadsAtNextStart`, `internal/config/outside.go:329`, the quiet load
the holder's merge asks, exported for it); that load's admin port; and serve's reading of the
box. It answers the addresses the switch may open the console on, a list never null, or one
reason from a fixed table, each one sentence naming no value (`console_lan.go:1085-1095`):

| Reason | Where | An off |
|---|---|---|
| `lanWhyEnv` | `BRIDGE_ADMIN_LAN_ADDRESS` or `BRIDGE_ADMIN_ADDRESS` holds a value | refused |
| `lanWhyFile` | bridge.yaml is no regular file, cannot be read, does not parse, or the next start's validation refuses it (`libraryRoots: []`, an `adminLANAddress` the field's check refuses) | refused |
| `lanWhyPortZero` | that start's admin port is 0, `00` included | refused |
| `lanWhyUnread` | the box's interfaces could not be read | taken |
| `lanWhyTable` | Windows' interface table could not be read | taken |
| `lanWhyHost` | an interface does not keep Windows' strong host model | taken |
| `lanWhyPlatform` | the platform cannot hold the console to an address's interface for its family | taken |
| `lanWhyNone` | the box holds no home-network address on an interface that is up | taken |
| `lanWhyPort` | a save of an address alone: the port its confirmation named is not the next start's | taken |

Where the box's addresses fall for more than one of `lanWhyTable`, `lanWhyHost`,
`lanWhyPlatform` and `lanWhyNone`, the first in that order is said (`consoleLANChoices`,
`:1174-1199`). The page offers the switch where the judgment does, and Off where bridge.yaml
holds an address and only the lack of one stands in the way; otherwise the switch is disabled
and the reason is its status (`:1140-1166`). The PATCH judges again inside its own turn of the
file's lock and refuses with the reason, 409 `console-lan-unavailable`, nothing written
(`internal/admin/handlers_api.go:2974-3000`); an address the judgment does not offer stays 400
`validate`, naming no value.

A refusal the holder makes before the switch's callback runs is answered by the judgment, made
again once the update has returned (`handlers_api.go:3627-3640`): where it refuses an off too
(the environment, the file, port 0), the answer is its 409 and its sentence, and otherwise the
holder's own answer stands. The holder's turn reads bridge.yaml as a file too
(`internal/config/lock.go:419`), so a directory, a pipe or a file this user may not read is
refused at the lock's read, and `compareTurn` refuses a file that does not decode or that the
next start would refuse as another writer left it: each now answers `lanWhyFile` where the
holder answered 500 `save-config`. A lock busy past its wait over a file that loads keeps the
holder's answer, since the judgment then refuses no off.

Each reason's test: `lanWhyEnv`, `TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress` (each
variable, and one set to the empty string, which sets nothing); `lanWhyFile`,
`TestAFileTheNextStartRefusesLeavesNoSwitch` (a file that does not parse, `libraryRoots: []`, a
public address, a directory, a file this user may not read) and
`TestAPipeAtTheConfigsNameIsNoFileToTheSwitch` (a named pipe, the page answering within its
watchdog); `lanWhyPortZero`, `TestAPortZeroInstallIsOfferedNothingAndToldWhy` and `:00` in
`TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue`; the five lacks of an address,
`TestEachLackOfAnAddressIsSaidApart`, each with an on refused, an off taken and the switch
unmovable after it, with `TestTheChoicesAreWhatTheSocketsReadingAdmits`,
`TestWindowsChoicesAreJudgedWithItsTable` and cmd/bridge's
`TestServeJudgesTheSwitchsChoicesWithItsOwnTable` for the ranking and serve's wiring;
`lanWhyPort`, `TestTheSwitchSavesThePortItConfirmed`.

### What the contract removes

F9 of bd139ab4's findings: each finding on 37e7aefc, one line each, its disposition read from
the source at 37e7aefc and here (this list indexed the first switch's items until F10 of
2c1dd320's findings corrected it).

- The Settings sidebar's advice under `BRIDGE_ADMIN_LAN_ADDRESS`: removed by the contract, the switch withdrawn under either variable; the sidebar returns to main's text (`layout.html` and `internal/consolelan/words.go` as at ba960ee7).
- The confirmation naming an address the variable overrides: removed by the contract, the switch withdrawn under either variable; its "then also answers" was F3 of bd139ab4's.
- The answer read from bridge.yaml after the lock (`handlers_api.go:3629` at 37e7aefc): F1 of bd139ab4's, the answer decided in the turn.
- A file not read or not decoded said as a next start that answers locally, a named pipe waited on (`os.ReadFile` in `consoleLANFileKey`, `console_lan.go:1089-1090` at 37e7aefc): removed by the contract, `config.ReadFile` and the next start's load saying `lanWhyFile`.
- Port 0 from `BRIDGE_ADMIN_ADDRESS` under a fixed port saved in Settings: removed by the contract, the switch withdrawn under either variable.
- A gone address left selectable after an off on the page: F2 of bd139ab4's.
- The empty choice said as no address on the box on macOS, on a platform with no hold and over a weak Windows table: the contract's reasons (`lanWhyPlatform`, `lanWhyHost`, `lanWhyTable`).
- The stale tab's Save run with its switch unchecked: F4 of bd139ab4's.
- An off over an empty line said as nothing changed: F6 of bd139ab4's.
- An address the field's check refuses, masked by the variable, said as where the next start opens: removed by the contract, the variable withdrawing the switch and, without it, the next start's load refusing the file (`lanWhyFile`).
- A pick while the switch is off sending an off: refuted by line, the select's listener saving only while the switch is on (`app.js:5312` at 37e7aefc).
- No CI run on 37e7aefc: a run of the process, not of this code; CI runs after each push.

`…TheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo`,
`…AnInvalidLineTheVariableMasksIsSaidWithoutItsValue` and the case under the variable of
`TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff` were retired with the variable's
words, and `TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress` pins `lanWhyEnv`.

### F1 to F8

Each says what bd139ab4 did, the test that fails at 33e5acd9 (bd139ab4's behaviour under the
seams the tests drive) by assertion, and the fix, by line.

- **F1** The PATCH answered from bridge.yaml read again after its lock was let go
  (`handlers_api.go:3629` at bd139ab4), so another writer's line read as the save's own. The
  answer is decided in the turn, from the judgment's read under the lock
  (`handlers_api.go:2988-2991`), and nothing reads the file after it.
  `TestTheAnswerIsTheTurnsAndNotAWritersAfterIt`: an off, another writer putting the line back
  once the update has returned (`testAfterSettingsSave`, a per-Server hook, nil in production);
  `unchanged` at 33e5acd9, `restart` now.
- **F2** After an off left no address offered, the select kept the gone address and the switch
  was enabled again (`app.js:5291`, `:5307` at bd139ab4). The page draws the switch and the
  select again from the bridge after every answer, a refusal's included: the choices replaced,
  the select hidden where there are none, the switch enabled only where the judgment lets it
  move (`app.js:5294-5309`). `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`'s
  three new cases: the last address gone before an off reaches the save, gone once the off is
  saved, and gone before an on reaches the save, refused and drawn again.
- **F3** The confirmation said the console "then also answers". It asks to have the bridge try
  the address from its next start, and the page's warning says the next start tries to open it
  (`console_lan.go:1146-1147`, `app.js:5279`). `TestTheSwitchSaysWhatItOpensBeforeItOpens`, and
  `TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt`, which also requires each save to
  carry the port it confirmed (`?consoleLANPort=`, `app.js:5284`), a stale one refused
  (`handlers_api.go:2984`): `TestTheSwitchSavesThePortItConfirmed` saves a port of 7790 from
  one tab and turns the switch on from a tab rendered at 7789.
- **F4** The stale tab's Save ran with its switch unchecked. It runs with the stale tab's switch
  checked and its address selected, and Save's body still carries no `adminLANAddress`
  (`TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt`). The change is the test's
  alone and passes at 33e5acd9, since Save's payload never carried the switch; a control that
  adds the checked switch's address to `buildSettingsPayload` turns it red (below).
- **F5** Refuted by line: at bd139ab4 the select's change sends a save only while the switch is
  on (`app.js:5312`, `pick?.addEventListener("change", () => (on.checked ? put() : undefined))`),
  unchanged since. `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`'s case of the
  address gone before an on picks an address with the switch off and requires no request for it.
- **F6** An off over an empty line answered "Nothing changed". An empty line and no line are
  alike: `unchanged`, no restart, and the reason says the empty line goes
  (`handlers_api.go:2988-2989`). `TestAnEmptyLineIsNoLine`.
- **F7** The choices started nil and the field was `omitempty`. They start as `[]string{}`
  (`console_lan.go:1115`, `:1175`) and the GET carries `"choices":[]` (`:1073`).
  `TestTheChoicesAreAListNeverNull` reads the raw response; cmd/bridge's
  `TestServeJudgesTheSwitchsChoicesWithItsOwnTable` wants `[]string{}`.
- **F8** The page cases passed by skipping where node was missing. They fail there unless
  `BRIDGE_SKIP_NODE_TESTS` names the skip, which `make test` sets only where node is not on
  PATH (`Makefile:23-27`). CI's legs run `go test` itself, never `make test` (the race shards
  through `.github/scripts/test-shard.sh`, and the Windows and macOS legs), so the variable is
  never set there and the cases run where node is: B761's record has a page case failing in CI
  "on every runner that has node (macOS, Windows, the Linux admin shard)". On this host, with
  node off PATH: at 33e5acd9's tree `TestTheSwitchSavesOneRequestAtATime` exits 0, skipped; now
  it fails naming the variable, and with `BRIDGE_SKIP_NODE_TESTS=1` it is skipped by that name;
  with node it passes; and `make` sets the variable to `1` without node and to nothing with it.

### Red first, for the switch offered where it is simple

Commit 33e5acd9 carries the tests and the seams they drive (the reasons' constants, the
choices' second answer as a reason, `testAfterSettingsSave`) with bd139ab4's behaviour. There
`go test ./internal/admin/` fails by assertion in sixteen tests:
`TestAFileTheNextStartRefusesLeavesNoSwitch`, `TestEachLackOfAnAddressIsSaidApart`,
`TestTheAnswerIsTheTurnsAndNotAWritersAfterIt`, `TestAnEmptyLineIsNoLine`,
`TestTheChoicesAreAListNeverNull`, `TestASaveTakesOnlyAnAddressTheSwitchOffers`,
`TestAPortZeroInstallIsOfferedNothingAndToldWhy`, `TestWindowsChoicesAreJudgedWithItsTable`,
`TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`,
`TestTheSwitchSavesThePortItConfirmed`, `TestTheSwitchRefusesWhatInitRefusesAndNamesNoValue`,
`TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress`, `TestTheSwitchOffersTheBoxsOwnAddresses`,
`TestTheChoicesAreWhatTheSocketsReadingAdmits`, `TestTheSwitchSaysWhatItOpensBeforeItOpens`
and `TestTheSwitchSavesOnItsOwnAndAStaleTabsSaveCannotReopenIt`; and
`TestAPipeAtTheConfigsNameIsNoFileToTheSwitch` fails by its watchdog, the page's read waiting
on the pipe. `go test ./cmd/bridge/` fails `TestServeJudgesTheSwitchsChoicesWithItsOwnTable`
(nil choices). The rest pass there: the three tests of who may switch it, the holder's
conflict, the equivalent spelling, the page's wiring, one request at a time, the matrix test
and cmd/bridge's two serve tests.

### The budget, for the switch offered where it is simple

The code alone against main ba960ee7 (`git diff -U0 ba960ee7` over internal's and cmd's Go,
JavaScript and HTML, tests and `.mjs` files left out, blank and comment lines not counted):
net +218 (+220, −2), at its cap of +218.

### Runs on the switch offered where it is simple, fd763a72

The commit after it adds this section alone, so these runs are of the code it records.

- **Negative controls**, twenty-eight, each an exact-once mutation of the committed files, the
  failing tests predicted by name before the run, the bytes put back from memory and the tree
  clean after each; every one went red where predicted, some also in the tests beside it that
  read the same answer, none skipped: `BRIDGE_ADMIN_ADDRESS` not read; a variable set to the
  empty string read as set; bridge.yaml decoded without the next start's validation; the
  file's reason said as the environment's; port 0 read as the spelling `"0"`; the save
  refusing an off for the lack of an address; the page offering no off where only that lack
  stands; an unread Windows table said as a weak one; the choices starting nil (internal/admin
  and cmd/bridge); the GET leaving an empty list out; the answer corrected by a read of
  bridge.yaml after the lock (F1); an empty line's going not said, and an empty line read as a
  line (F6); the confirmed port not checked, the page sending no port, and the page keeping the
  port it was drawn with; the holder's early refusals keeping the holder's answer; an address
  the judgment does not offer taken; the redraw keeping the old options, the select shown with
  none offered, the switch enabled again whatever the judgment says, and a refusal not drawn
  again (F2); the warning saying the console answers at the next start, and the confirmation
  asking to open it (F3); Save's payload carrying the checked switch's address (F4); a pick
  while the switch is off sending a save (F5); the reason not said where the switch cannot
  move; and the page's switch never disabled by the judgment.
- **One assertion was added after the fix**: the redraw keeping the old options first passed
  every test, since no test read the options a redraw drew. fd763a72 has the harness print the
  options' values and the gone-address cases require the placeholder and the addresses offered
  now (`TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`); that control then went red.
- **The gate** in the build slot: `make fmt` changing nothing, `make vet`,
  `GOOS=windows go vet ./internal/admin/ ./cmd/bridge/`, `go vet ./...` for windows, darwin
  and linux/386, `make docs-check`, `make test P=8 TEST_PKGS='-count=1 ./...'` with node on
  PATH (94 packages ok in 2,104 s; cmd/bridge 2,070 s, internal/admin 1,659 s), and `make build-all` (33 s).
- **`-race -count=20`** of the tests in the files these commits touched: internal/admin's 25
  (the switch's three files and the matrix test) as four lanes of five runs, 408 s each,
  cmd/bridge's 5 (the switch's serve tests and the writers' census) in 186 s, and
  internal/config's 9 console-LAN tests in 3 s, all ok.
- **The rule's move**: `scripts/doc-split/verify_moves.py --base 33e5acd9` finds two blocks
  gone, both rewritten by ccc36385 (the rule's entry, now its line and its long form in
  `ops/History-rules-auth-tls.md`, and the matrix table, whose `adminLANAddress` row changed),
  and none of the 38 phrases the repository cites in instruction files broken.

### The findings on 2c1dd320, F1 to F10

F1 to F10 here are the findings on 2c1dd320; those under "F1 to F8", above, were bd139ab4's.
Each says what 2c1dd320 did, the test that fails at 9ed822d5 (2c1dd320's behaviour under the
seam its tests drive, the two new reasons' sentences) by assertion, and the fix in 3f9698e3.

- **F1** A save the bridge took, the reading of the settings after it failing, was drawn as
  before it (`undo()`, `app.js:5305` at 2c1dd320): an on read as off. The switch never undoes
  a save the bridge took, undoes at once a refusal the bridge answered, and draws itself from
  the reading, or, where it fails, keeps the taken save and says the page could not read the
  settings again; a save whose answer was lost (no status: the bridge may have taken it), its
  reading failing too, is said unknown and the switch withheld (its controls hidden) until a
  reading answers; and a reading that fails never draws a withdrawn switch again (3f8f24e0).
  `TestATakenSaveStaysDrawnWhereSettingsCannotBeReadAgain`: on and off with the reading failed,
  a refusal with the reading failed (59037856), the real PATCH taken with its answer dropped and
  the reading failed, and a reading that withdraws the switch.
- **F2** An address saved with no confirmed port, or beside another setting in one request, was
  taken (`handlers_api.go:2984` at 2c1dd320 compared a port only where one was sent). The PATCH
  takes `adminLANAddress` only as its request's one member, judged by the members the request
  carried (a decode of the object as sent: the settings' own decode drops a member they lack and
  reads a null as none), and an address only with its confirmed port: 400 `validate`
  otherwise, nothing written; each member is named as the decode matches it, whatever its case,
  since 3f8f24e0: the field spelled `AdminLANAddress` beside a new `adminAddress` was taken
  before it. `TestTheSwitchsSaveIsItsFieldAloneWithThePortItConfirmed`: no port, an empty one,
  the old port beside a new `adminAddress`, an off beside port 0, a member the settings lack, a
  null one, the field null, and the field named in another case beside a new `adminAddress` or
  with no port (3f8f24e0), each 400, the file's bytes unchanged; a
  stale port 409; an off alone with no port taken; each success read back by the next start's
  load. The all-fields report test saves the field in a request of its own, and the matrix
  test, the admin helper and serve's helper confirm the console's port.
- **F3** A `!!binary` address, which the next start decodes, read to the raw key as none: the
  page said the console answers locally and an off answered `unchanged`. The judgment takes the
  address the next start's load decodes, as netip writes it, the raw key telling an empty line
  from none alone. `TestTheSwitchReadsTheAddressTheNextStartDecodes`, two files of their own: the
  switch on at the decoded address and its save `unchanged`; and an off as a fresh file's first
  write, `restart`, the restart asked and the key gone.
- **F4** Under `BRIDGE_ADMIN_LAN_ADDRESS` with no line in the file, the page drew the switch
  off beside the variable's sentence. Where the switch cannot move, the page draws its reason
  alone: no switch, no select, no word of where the next start answers (`settings.html`, the
  controls inside `{{if .Usable}}`; the status said only where the switch can move).
  `TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress`, each variable; and
  `TestAPortZeroInstallIsOfferedNothingAndToldWhy` and `TestTheSwitchOffersTheBoxsOwnAddresses`,
  changed with the fix, the second requiring since f22b22f1 that a withdrawn switch's status
  say nothing of where the next start answers.
- **F5** A bridge.yaml changed on disk to public mode, with no LAN key, drew the switch and the
  assurance that the next start answers locally. The judgment withdraws the switch where the
  next start's console is not the one running: public mode, the setting the control plane's,
  or another admin host or port than this console started on (`Server.bootAdmin`, recorded at
  `New`: the holder publishes a saved `adminAddress` at once, while the socket serves the old
  one), in `lanWhyStaged`, which the turn's refusal of a deployment another writer changed
  answers too. `TestTheSwitchIsOfferedOnlyWhereTheNextStartsConsoleIsTheOneRunning`, each
  change on disk alone, the running console loopback and the operator's: public mode at the
  same host and port, the setting the control plane's and another loopback host at the same
  port, the page and both saves; `TestTheSwitchSavesThePortItConfirmed`, a port another tab
  saved (it took a save at the new port before; changed on purpose, its comment says why), and
  a confirmed port a page from another start drew; and
  `TestASameTabSaveOfTheConsolesPortWithdrawsTheSwitchAtOnce`, the page's own Save drawing the
  switch again as it lands, and a later Save whose reading fails leaving it withdrawn
  (3f8f24e0), which `TestTheSettingsPageWiresTheSwitch` pins in `initSettings`.
- **F6** A failure the save's turn met before its callback was answered by reading bridge.yaml
  again after the lock (`handlers_api.go:3633` at 2c1dd320), so a file repaired in between read
  as the holder's error. The answer comes from the failure the turn returned: its read's
  (`config.TurnReadError`, which keeps the read's words), a file found not decoding, gone or
  left unloadable in the file's sentence, a deployment changed in `lanWhyStaged`, every other
  failure the holder's own answer. `TestTheTurnsOwnFailureIsTheOneTheSaveAnswers`: bytes that do
  not decode and a read that fails in the turn, the file reading well after it, each 409 in the
  file's sentence; a lock held past its wait and a write that fails keep the holder's answers.
- **F7** On Windows the switch's fixtures read their box beside no host table, which refuses
  every address there, so the page drew no select and the page cases failed. Both fixtures hand
  a table keeping the strong host model on each interface their box lists
  (`lanSwitchStrongTable`, in `newLANSwitchServer` and the matrix test); the windows-latest run
  after the push is its test.
- **F8** A Windows table read without a row for an interface holding an address was said as one
  that could not be read. It has a sentence of its own (`lanWhyPartial`), ranked after the
  unread table's. `TestAReadingNotWholeIsSaidApartFromATableThatCannotBeRead`.
- **F9** Over a file with an address and a box offering none, the page drew no select
  (`{{if .Choices}}`), so an address back by the reading after an off could not be chosen until
  a reload. The select is drawn in every offered switch, hidden where there is no choice.
  `TestAnOffOnlySwitchDrawsTheAddressThatReturns`: the select there and hidden, the off, the
  address back by the reading after it, chosen and turned on.
- **F10** This record's list of what the contract removes indexed the first switch's items, and
  the History file's header called its entry a verbatim move. The list now gives each finding
  on 37e7aefc its disposition, read from the source at 37e7aefc and here, and the header names
  the rewrites, ccc36385's and the one for 3f9698e3's code.

### Red first, for the switch offered where its state is the next start's

Commit 9ed822d5 carries the tests and their seam, the two new reasons' sentences, with
2c1dd320's behaviour. There `go test ./internal/admin/` fails by assertion in twelve tests:
`TestTheSwitchReadsTheAddressTheNextStartDecodes`,
`TestTheSwitchIsOfferedOnlyWhereTheNextStartsConsoleIsTheOneRunning`,
`TestASameTabSaveOfTheConsolesPortWithdrawsTheSwitchAtOnce`,
`TestAnOffOnlySwitchDrawsTheAddressThatReturns`,
`TestTheSwitchsSaveIsItsFieldAloneWithThePortItConfirmed`,
`TestATakenSaveStaysDrawnWhereSettingsCannotBeReadAgain`,
`TestTheTurnsOwnFailureIsTheOneTheSaveAnswers`,
`TestAReadingNotWholeIsSaidApartFromATableThatCannotBeRead`, `TestTheSettingsPageWiresTheSwitch`,
`TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`, `TestTheSwitchSavesThePortItConfirmed`
and `TestTheSwitchSaysWhenTheEnvironmentHoldsTheAddress`; the other twenty-two pass there, and so
do cmd/bridge's console-LAN tests and its source guards. The two tests 3f9698e3 changed,
`TestAPortZeroInstallIsOfferedNothingAndToldWhy` and `TestTheSwitchOffersTheBoxsOwnAddresses`,
fail by assertion at 9ed822d5's tree from `git archive`, the three switch test files copied in.

### The budget, for the switch offered where its state is the next start's

`git diff --numstat 2c1dd320` over the production Go, JavaScript and template, comments and blank
lines counted: +91, −42, net +49, of a cap of +120 added and +50 net (+89 at 3f9698e3; 59037856
drops a line, and 3f8f24e0 adds three).

### Runs on the switch offered where its state is the next start's, e326883f

The commit after it adds this section alone, so these runs are of the code it records.

- **Negative controls**, twenty-eight, each an exact-once mutation of the committed files, the
  failing tests predicted by name before the run, the bytes put back from memory and the tree
  clean after each; every one went red where predicted, some also in the tests beside it that
  read the same answer, none skipped: the address read from the raw key (F3); a staged public
  mode, a staged control plane's setting, the next start's admin address not compared, and the
  running address taken from the live holder in place of the boot's (F5); where the next start
  answers said wherever an off is taken, and the switch drawn where it cannot move (F4); an
  off-only switch not offered, the select shown with no choice, and the select drawn only with
  choices (F9); the field taken beside other members, an address with no confirmed port, the
  field null, a stale confirmed port taken, and the field matched by its exact name alone (F2);
  the turn's read failure, a file found not decoding, a file left unloadable and a changed
  deployment each keeping the holder's answer, every failure of the turn said in the switch's
  sentence, and the read failure not marked in `internal/config` (F6); a refusal not undone, a
  lost answer taken for a refusal, the switch never withdrawn on a redraw, and a failed reading
  drawing a withdrawn switch again (F1); Save drawing the switch no more, and the wiring handing
  Save no redraw (F5); a reading not whole said as an unread table (F8).
- **Two controls needed a second run.** Where the next start answers said wherever an off is
  taken first passed every test, since none read a withdrawn switch's status where the box
  offers no address and the file holds no line; f22b22f1 asserts it, and the control then went
  red. Every failure of the turn said in the switch's sentence first failed to build, its
  mutation leaving a variable unused, which proves nothing; restated to compile, it went red.
- **What followed the fix**: 59037856 drops the record of a taken save made before the reading
  after it, which the redraw overwrites from the same controls, disabled until then, before
  anything reads it, a line a control would have left green; and a reading of the code found two
  more, which 3f8f24e0 fixes, each with its case red at f22b22f1 and a control: the member
  matched by its exact name while the decode takes it in any case, and a failed reading drawing
  a withdrawn switch again.
- **The gate** in the build slot: `make fmt` changing nothing, `make vet`,
  `GOOS=windows go vet ./internal/admin/ ./internal/config/ ./cmd/bridge/`, `go vet ./...` for
  windows, darwin and linux/386, `make docs-check`, `make test P=8 TEST_PKGS='-count=1 ./...'`
  with node on PATH (94 packages ok in 2,100 s; cmd/bridge 2,073 s, internal/admin 1,684 s),
  and `make build-all` (34 s).
- **`-race -count=20`** of the tests in the files these commits touched: internal/admin's 34
  (the switch's four files, the matrix test and the all-fields report test) as four lanes of
  five runs, 530 s each, cmd/bridge's 5 (the switch's serve tests and the writers' census) in
  185 s, and internal/config's 54 (its console-LAN tests and the config lock's, Windows' aside) in
  130 s, all ok.
- **The rule's change**: `scripts/doc-split/verify_moves.py --base 3f9698e3` finds four blocks
  gone, each rewritten by ec801356 (the rule's line, the History file's header and entry, and
  the matrix table, whose `adminLANAddress` row changed), and none of the 38 phrases the
  repository cites in instruction files broken.
