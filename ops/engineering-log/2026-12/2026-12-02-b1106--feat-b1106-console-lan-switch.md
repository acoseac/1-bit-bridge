## 2026-12-02 — B1106: a switch in the console's Settings for the console on the home network

Branch `feat/b1106-console-lan-switch`, from main a4d77146. Commit 268761fc holds the tests, the
seam they drive and the matrix row, the next commit the switch, its rule and this record.

### The request

B989 (0.2.4) opens the console on the home network, with no login, only through bridge.yaml's
`adminLANAddress`, `BRIDGE_ADMIN_LAN_ADDRESS` or `bridge init --admin-lan-address`, and its
design set a Settings switch aside (`ops/plan-b989-lan-console-design.md`, §11, alternative 9:
a person at the box has the file). The owner asked for the switch on 2026-12-02: on a headless
box (the Pi) that person has the file only over SSH.

### What the switch is

- **One field of the settings PATCH**, `adminLANAddress` (`settingsPatch`), through
  `CfgHolder.Update` like every other: the managed-field refusal reaches it by reflection, the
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
  refusal is 400 `validate`, naming the field and never the value. The save takes any address
  that check takes, as the file and the flag do: whether the box holds it is runtime state,
  which the socket reports (`waiting`, `address_not_on_this_box`), and Validate is a shape
  check.
- **Restart-bound, both ways.** Serve builds the socket's plan once, from its boot snapshot
  (`consoleLANPlanFor`), and B989 has no live rebind; making one would change the listener's
  lifecycle beyond B989's, which the brief's exit forbids. After an off the socket serves until
  the bridge stops, a page open on it included; after an on it binds at the next start, or
  says `waiting` where the box does not hold the address then, and binds at a later reading
  once it does. The page says a restart applies it, what an open page keeps until then, and,
  once saved, what runs until the restart (`Pending`, read from the socket's state).
- **The environment.** Where `BRIDGE_ADMIN_LAN_ADDRESS` set the address at the start, the switch
  says so and what turning it off takes (`consolelan.SourceWords`' words for the variable), and
  its save's reason names the variable: it sets the address again at the next start. A save
  of any other setting writes the file's own value, never the variable's (B761's rule,
  `filedEnvValues`); over an empty key that value writes no key, as any console save of B989's
  drops an empty key (the plan's §2.5, item 6).
- **The choices** are the box's addresses that a reading admits as the socket's
  (`consoleLANChoices`): each address goes through the socket's own `consoleLAN.read` (held
  once, on an interface up and running, neither loopback nor point-to-point, with a network),
  `consolelan.Decide` for the platform (macOS holds no IPv6 address) and the field's check.
  Serve hands the console its reading (`admin.Deps.ConsoleLANInterfaces`, the plan's seam).
  None, or a box that cannot be read, offers no address and the switch cannot be turned on; an
  address the file holds that is not among them is shown and selected (`Gone`), the switch
  still on, so it can be turned off or moved. On Windows the strong host table is not judged
  here: the socket's state says it at the restart.
- **Never part of Save.** The switch's controls have no name, so neither FormData nor
  `buildSettingsPayload` sees them, and `wireConsoleLANSwitch` sends a request of its own on a
  deliberate change: the address after a confirmation in the page's words (the URL,
  `consolelan.NoLoginWords`, `consolelan.RollbackWarning`), or the clear. A Save from a tab
  rendered while the switch was on cannot open the console again after another tab closed it.
- **What a save cannot keep**: comments in bridge.yaml. Every console save marshals the config
  whole, as it always has (B761's rule refuses re-encoding through a `yaml.Node`).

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
comments included): +190, −0, of a budget of +200, −20.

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
