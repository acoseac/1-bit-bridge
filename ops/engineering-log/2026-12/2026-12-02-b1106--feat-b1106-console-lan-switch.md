## 2026-12-02 — B1106: a switch in the console's Settings for the console on the home network

Branch `feat/b1106-console-lan-switch`, from main a4d77146. Commit 268761fc holds the tests, the
seam they drive and the matrix row, the next commit the switch, its rule and this record.
Commit 04cf665e holds the tests of what that switch got wrong and the seams they drive, the
commit after it the fixes, their rule and "What the first switch got wrong", below.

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
   still fail (`app.js:5283`). `TestTheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo`,
   `TestAnInvalidLineTheVariableMasksIsSaidWithoutItsValue` and
   `TestAGoneAddressMovesToTheOneOfferedAndAnEmptyBoxStaysOff`'s case under the variable.
2. **The answer was the live value's, which the variable overlays.** A save that left
   bridge.yaml's line as it was could answer `restart`: under the variable B761 writes the
   file's own line back where the save leaves the variable's value (`filedEnvValues`,
   `internal/config/runtime.go:496`), and an off over a file with no line changes nothing. The
   turn's answer is kept, and corrected by what the save committed: the line is read in the
   save's turn and after it, and one as it was answers `unchanged`
   (`handlers_api.go:2986`, `:3629-3631`). `TestTheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo`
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
`TestTheSwitchSaysWhatBridgeYAMLAndTheVariableEachDo`,
`TestAnInvalidLineTheVariableMasksIsSaidWithoutItsValue`,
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
