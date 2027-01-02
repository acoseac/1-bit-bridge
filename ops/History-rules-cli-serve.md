# Long form of `.claude/rules/cli-serve.md`

> Moved verbatim from `.claude/rules/cli-serve.md` on 2026-10-18 so it stops loading with every matching file. **These entries are still binding.** The rules file keeps each one as a single line (its bold title plus its own "Don't…" sentences, ending `→ History-rules-cli-serve.md`); this file keeps the reasoning, measurements, rejected alternatives and the full don't-undo list. Change an entry here and its line in the rules file in the same commit. Since 2026-12-08 (B1251) the lines of sixteen backup and restore entries are in `.claude/rules/backup.md`, split from `cli-serve.md` for its budget (`cli-serve.md` keeps its other backup and restore entries, the shared data-dir and config lock-order rules among them), and their long forms stay here: change such an entry here and its line where it is. Each `##` below names the rules-file section the entries came from; entries inside a section keep their original order.

## The CLI and the serve wiring (`cmd/bridge`)

- **`bridge init`'s preflight grades the install that is THERE — all of
  it, not just its certs.** #951/#952 taught it to read the config at the
  target path and copied the cert fields; the `doctor.Deps` literal kept
  hard-coded `APIPort: 7788, AdminPort: 7789` and never set `OwnPIDFile`.
  So a public-mode install on `:443` was graded against two ports nothing
  uses — free, therefore `port-api: ok`, a check passing because the thing
  it guards is ABSENT — and a re-init while the operator's own bridge runs
  found 7789 bound, skipped checkPort's whole "is it us?" ladder for want
  of a pid file, and ABORTED. The call site's own comment named that
  situation as a reason to pass `--skip-doctor`, i.e. the defect worked
  around in prose inside the command whose job is to grade the install.
  `withExistingInstallDeps` carries ports and pid file too, and is named
  for what it does rather than for certs — a name that says otherwise is
  how the next field gets left out. The first-install skip keeps its own
  control. (#963) The one part of that install it leaves ungraded is a
  port a rewrite moves off (2026-09-28, the "…on a certain rewrite" bullet
  below); the certificate and the data dir are graded as ever.

- **…and grades the ports it is about to SAVE, which is a different
  question** (#970). Where the install's config loads, the preflight
  grades the install's current ports (where none loads, the next
  bullet's), all of them on a run that keeps the config and those a
  rewrite keeps on one that does. For the certificate that is right and
  deliberate — init does not rewrite the pair on disk.
  For the ports it was backwards: a rewrite wrote the run's own addresses,
  so an install on `:9090`/`:9091` was graded on those, passed, and was
  then handed `:7788` / `127.0.0.1:7789`. A second narrow pass
  (`doctor.RunPortChecks`) grades what the config will contain, BEFORE
  `Save`, so a refusal leaves the existing config intact — and only over
  the ports that CHANGED, since an unchanged one was already graded
  correctly. Since backlog B125 a same-posture rewrite that names neither
  address flag keeps the install's listen and admin addresses, so that
  first pass already grades what will be saved; it keeps a public console's
  only while the same side, the bridge or a proxy, ends its TLS (backlog
  B1875, the "A rewrite replaces the SETTINGS" bullet below). A named flag,
  a posture change, or a console whose TLS changes sides still writes the
  new addresses, and the second pass grades only the ports that changed.

- **…and each port check, init's and both doctors', asks for the address
  the bridge will bind, after 127.0.0.1 and ::1: `doctor.Deps.APIAddress`
  and `AdminAddress`, as the settings spell them, on the number that is
  graded; on a rewrite, the address the run will write** (2026-12-28,
  backlog B1835). The checks tried the port on those two alone and called
  it free where neither was held, while the bridge binds what its settings
  name, `:7788` as init writes them. macOS and Windows let 127.0.0.1 be
  bound beside another program's listener on every address. So the doctor
  said "free (:7788)", init saved its settings, installed the service and
  said "Done.", and the bridge stopped at "listen :7788". Linux refuses
  both binds beside such a listener, and there it took a program on one
  other address: 127.0.0.2, or the computer's own on its network.

  Where neither of the two is held and at least one is free,
  `probeConfigured` now asks for the host the settings name, spelled as
  they spell it: the bind serve itself will make. Its answer is the
  port's: free, the "not bindable" warning with the error serve would stop
  at, or in use. "In use" climbs the two ownership ladders (`checkPort`,
  `checkChosenPort`) as it does from 127.0.0.1, because a running bridge
  holds that address itself. A failure there and then would fail every
  doctor run beside a running bridge, and refuse every init run again.

  A wildcard is asked for only where the settings name one. The console is
  on 127.0.0.1 by default, and a program with its port on another address
  is not in its way. The comment over `checkPort` gave that as the reason
  to ask loopback alone for both ports, though the API is on every address
  by default. 127.0.0.1 and ::1 are bound once: where the settings name one
  of them, its first answer counts, so `[::1]:7788` on a host without IPv6
  is the warning and not 127.0.0.1's "free". A host name is asked for
  nowhere, since a check must not wait on a lookup, and with no address the
  two answer alone, as before. The port is the number that is graded, so a
  verdict is always about the port it names.

  On a rewrite the first pass asks where the run will write
  (`addressARewriteBinds`). Its numbers are the install's (the "…and on a
  certain rewrite" bullet below), and a rewrite can keep a number and
  change the host. A console going from `127.0.0.1:7789` to `0.0.0.0:7789`
  is asked for as 0.0.0.0, and one going back is not refused over an
  address it leaves. Of the run's two addresses the one that names the
  number counts, the same role's first: the other role's is for a console
  that takes over the old API port, or an API that takes the console's.
  The second pass could not do this, since it clears the pid file (the "is
  it us?" bullet below) and would refuse a running bridge its own port. It
  takes the final pair beside the final numbers, and still refuses a
  rewrite that swaps the two ports while the bridge runs.

  **Don't try a wildcard in place of an address that names one, look a host
  name up, take the port from the address, answer that try's "in use" ahead
  of the ownership ladders, or ask on a rewrite for the address the run
  leaves.** The socket of `adminLANAddress` is not asked for, and a port can
  still be taken between the check and the start.
  `TestAPortCheckAsksForTheConfiguredAddress`,
  `TestAPortHeldOnTheConfiguredAddressClimbsTheSameLadders`,
  `TestAPortHeldOnEveryAddressIsNotFree`,
  `TestAPortNothingHoldsIsFreeOnEveryAddress`,
  `TestAPortNoCheckGradesIsAskedForNowhere`,
  `TestThePortChecksAreHandedTheAddressesTheBridgeBinds` and
  `TestAddressARewriteBinds` pin it, and on Linux, over a port held for
  real, `TestAPortHeldOnOneOtherAddressIsNotFree`,
  `TestInitRefusesAPortHeldOnAnotherAddress`,
  `TestInitSkippingTheDoctorTakesAPortHeldOnAnotherAddress`,
  `TestInitTakesAPortItsOwnBridgeHoldsOnAnotherAddress`,
  `TestInitRewriteOntoLoopbackIsNotRefusedOverAnotherAddress` and
  `TestDoctorReadsAPortHeldOnAnotherAddress`.

- **…and where no install's config loads, the preflight grades the ports
  this run WRITES, from the one definition the config is built from**
  (2026-09-28). It kept init's 7788 / 7789 there, on a first install and
  over a config that does not load, whatever the run wrote. A `--public`
  run writes `:443` or `--listen-address` and 7789 or `--admin-address`, so
  another process on 7788 (a second bridge beside the operator's, say)
  refused a public first install, and a public re-init over a broken
  config, over a port neither would bind: measured with the real binary,
  exit 1 on `[FAIL] port-api :7788 in use`, and exit 0 now.
  `initAddresses` is the ONE definition of the addresses a run writes when
  it names a flag or changes posture, and of a first install's. The config
  is built from those variables, and the preflight is seeded with them,
  which `withExistingInstallDeps` still replaces with the install's own
  where the config loads (and reports whether it did). A same-posture
  rewrite that names neither address flag overlays the file's addresses
  onto the same variables before the preflight (`addressesARewriteKeeps`,
  backlog B125; a public console's only while the same side ends its TLS,
  backlog B1875), so the preflight and the saved config still share one
  pair. **Don't seed the preflight from anything else, or build the
  config's addresses anywhere else**: a divergence reaches only the second
  pass, which runs after init has made its data dir. Where no config loads that pass now grades
  nothing, and its `OwnPIDPortsUnknown` exception (the "…over a config
  that is there and does not load" bullet) stays for a port that could
  differ. **A refusal on the run's ports says so under the report**
  (`portsThisInitWrites`, printed only when a port check FAILed on the
  run's ports: where no config loaded, or on a rewrite, the next
  bullet): those lines are the run's choice, not a verdict about
  an install, and the checks' own hint names a bridge.yaml, where a run
  chooses its ports with `--listen-address` and `--admin-address`. **An
  address flag the config would refuse is refused before the preflight**
  (exit 2, `initAddressFlagsError`), which has no port to grade for it; a
  public run's was refused only at the validation before Save, after a
  preflight that graded 7788 in its place. **Both flags apply in either
  posture** since 2026-09-28: a loopback run read neither, and saved
  `:7788` / `127.0.0.1:7789` with exit 0 and no word, whatever it was
  given, `0.0.0.0` and an address with no port included. **A loopback
  run's `--admin-address` must name a loopback host**
  (`config.ValidateLoopbackAddress`, the rule `Validate` holds that
  install's adminAddress to, now one function for the file and the flag):
  its console has no login, so binding loopback is its whole trust
  boundary. Don't honour a non-loopback one there and let `Validate` refuse
  it after the preflight, and don't widen the rule for the flag.

- **…and on a certain rewrite of an install whose config loads (`--yes
  --force`, or an interactive yes), the preflight grades only the
  install's ports the rewrite KEEPS** (2026-09-28). The preflight graded
  the install's old ports all the same: an install on `:X` / `:Y`, its
  bridge stopped, another process on X, and a `--yes --force` rewrite
  moving the API off X exited 1 on `[FAIL] port-api :X in use` (measured
  with the real binary, as a public run and as a loopback one), about a
  port the saved config never binds. `portsARewriteAbandons` lists
  the install's ports the rewrite binds in NEITHER role, and
  `doctor.Deps.AbandonedPorts` answers each ok "not checked: this rewrite
  moves off :X", with no probe; the second pass grades what the rewrite
  writes in their place, as before. Since backlog B125 a same-posture
  rewrite that names neither address flag keeps both, so that list is
  empty and the install's ports are graded as its own, but for the
  console's where its TLS changes sides (below). A rewrite moves a
  port when it names `--listen-address` or `--admin-address`, or changes
  posture, or moves a public console's TLS between the bridge and a proxy
  (backlog B1875). **Build that list over both roles,
  never per role**: a rewrite moving the console onto the old API port
  binds that port again, and a per-role list names it, so the second pass,
  which carries the same Deps while it grades that port as the new admin
  port, answers "not checked" and saves a port a stranger holds. **A kept
  port is graded as the install's, pid file and all**, and its refusal says
  it is a port this init would write (`portsThisInitWrites`). **An
  interactive run asks "Overwrite?" before the preflight** (2026-09-29,
  backlog B61), so its yes is the same certain rewrite, and a no keeps the
  config, whose ports its preflight grades, all of them, as for `--yes`
  without `--force`, and asks for no name it would discard. The decision
  is made once (`replace` / `keep` in initCmd) and read by the posture
  check, the preflight, the name prompt and the keep branch. Until then
  the question came after the preflight and the name prompt: a stranger
  on a port a yes would move off refused the run before it could ask
  (measured: exit 1, where the same flags with `--yes --force` exited
  0), and a no discarded the name just typed. #1081 had rejected the move
  as a reorder of every interactive re-init that "still leaves a
  no-answer grading the install"; a no keeps the install, so grading it
  is the right answer, and the reorder is one question moved ahead of the
  report. **It stays AFTER the library prompt**: that prompt ends a
  loopback run on a closed stdin ("input closed; aborting."), as it did
  before, where `confirm` would take its default, a no, which keeps the
  config and installs the service on nobody's say-so (a public run asks
  for no library, and reached that keep on a closed stdin before this
  change too). **And the run refuses a config that changed after it read
  it** (`configChangedSinceRead`, exit 1, the config not written): moving
  the question ahead of the preflight and the name prompt, which wait on
  the operator, put both between the decision and the write. Measured with
  the real binary: a config another init wrote while the name prompt
  waited was written over (exit 0, its name gone), where main had asked
  "Overwrite?" after that prompt, and a rewrite answered yes lost an edit
  made meanwhile (CodeRabbit's security review of #1106 named the window).
  The run keeps the bytes it read at its start (`configAsRead`, the read
  `readPriorInstall` parses) and compares them in the statement directly
  before `cfg.Save`, which `TestTheChangedConfigCheckIsTheStepBeforeSave`
  pins: its first place, before `refuseRewrite`, left the second port pass
  and the TLS load after it, and a change during them was still written
  over (CodeRabbit's next round). A refusal there can follow a first
  install's TLS mint, which the next run loads, as it loads the pair a
  failed Save leaves. What remains is Save's own staging and rename, which
  only an interprocess lock would close (#1043 declined one for
  `tokens.json`). The check also closes the change the old order let
  through: a rewrite keeps what it read, and a config written since would
  lose what its writer wrote. **Don't compare a stat**: bytes are what the
  rewrite keeps from, and a write in the same mtime tick passes a stat
  (#1043's rule for `tokens.json`).

- **The "is it us?" fallback must NOT reach a port the run is choosing.**
  `checkPort` answers ok or warn — never fail — whenever the pid in
  `OwnPIDFile` is alive and the owner probe could not rule it out (one it
  rules out FAILs: the #1029 bullet below): an unattributable port warns,
  and one merely owned by this uid is reported **ok** (the capability-bound
  `:443` case it exists for). A live bridge binds what ITS config says, so
  it cannot legitimately own a port absent from it; left set, an occupied
  NEW port read as "our bridge is still running", `HasFail` stayed false,
  and the config saved anyway — the check passing because the thing it
  guards is absent, one level in from the defect the pass exists for.
  Clear `OwnPIDFile` for a changed port, except where no config says which
  ports the running bridge binds: there it stays, confined to attribution
  (`OwnPIDPortsUnknown`, the "…over a config that is there and does not
  load" bullet below).
  `RunPortChecks` takes WHICH ports to grade, because port 0 is a legal
  value with its own verdict and cannot double as "skip this one".

- **…and clearing it did nothing on a host without lsof, because the
  verdict read which tools the host HAS** (#1021). `checkPort` ended in
  `if !portProbeAvailable() { return warn(…) }`, goreview F9's fix (#429)
  for a LIVE bridge that a host without lsof could not attribute. #640's
  liveness arm answers that case first, so all the fallback still saw was
  a port with no live pid of ours behind it: no pid file given, none
  readable, or a dead one. lsof cannot change that answer. With no pid it
  is never even asked (a logging shim counted zero calls), and a dead pid
  holds nothing for it to find. Yet its absence turned the Fail into a
  warn. In the stock `golang:1.26.6` image `bridge init` therefore
  saved an admin port another process held, on a first install, on
  #970's second pass, and on a re-init with the bridge stopped, and
  `bridge serve` then could not bind. Gating the fallback on an empty pid
  file would have fixed the reported tests and left the stopped-bridge
  re-init open. The fallback is gone, and `portProbeAvailable` with it:
  **a missing tool may explain a verdict; it never decides one.** lsof is
  Priority `standard` on Debian 13 and Ubuntu 26.04, so their minimal
  installs and container images lack it, while CI's Linux and macOS
  runners have it. `withoutLsof` sets `lsofPath = ""`, the state
  `resolveLsof` leaves on such a host, so the no-lsof leg runs on every
  runner.

- **…and grades no port at all from a config it could not load**
  (#1022). `buildDoctorDepsFor` seeds 7788 / 7789 and replaces them only
  from a config that loads, and the pid file's path comes from the same
  config. So a config that was named or found and did not load left the
  port checks grading a guess with no pid file behind it. Run by a user
  who cannot read a service-owned config (`bridge init` makes its dir
  0700), doctor warned about the config and then FAILed both ports,
  "another process owns this port", against the live bridge's own
  listeners: on every host with lsof, and since #1021 on every host. The
  runbook's validate-before-restart run on an edit with a typo got the
  same two false FAILs beside the real one, and an install off the
  defaults read "free" about ports nothing binds. For any load error,
  `ungradedConfigPortCheck` now answers ok "not checked", with the reason
  from `ConfigFile.problem` (config-file's own classifier), naming no
  port. **It runs before OwnedPorts and the bind probe**, so the answer
  cannot depend on who holds a guessed port. **ok, not warn**: config-file
  gives the one verdict about the config at #985's severity, a check that
  declines for a reason another line reports is ok elsewhere here too
  (config-dir's "not checked", tls-cert-sans, and tls-cert's since
  2026-09-29), and no consumer reads a
  port line's status (a Gemini consult argued warn for JSON consumers;
  declined on that census). **The trigger is a load error, never an absent
  config**: with nothing named or found, doctor runs before `bridge init`
  and the defaults ARE the ports init writes, so they are graded, and a
  held one still FAILs.

- **…and config-dir does not probe as a user who cannot read the config**
  (#1023). config-dir vouches that the BRIDGE can create and write the
  directory beside its config, and its two probes, a MkdirAll and a write
  of a file of its own, answer for whoever runs doctor. A user config-file
  reports as unable to read the config is not the one the bridge runs
  as, since the bridge reads it at every start. Yet beside #1022's "not
  checked" port lines, config-dir FAILed "not writable" against the 0700
  dir `bridge init` makes, so that run exited 1 and advised `bridge init
  --skip-doctor`, and `--fix` printed "created … but chmod 0700 failed"
  about a directory it had not created. Where that user may write,
  config-dir vouched ok for a directory the bridge may not. On
  `configUnreadable`, `checkConfigDir` now answers ok "not checked: the
  config in it is not readable by this user", **before the create as
  well as the write** (a config below an untraversable parent fails the
  create), and **whatever either probe would answer**. **Only that
  error**: a config that does not load was read by this user, who can be
  the bridge's, and it names its directory as well as one that loads (the
  directory comes from the PATH). A run that found nothing is by the user
  about to run `bridge init` there. Both keep the probe and its FAIL, as
  does init's own preflight (a nil lookup). **Ask which half is wrong
  before copying a decline**: the port lines decline for all three load
  errors because their INPUT is the guess, and config-dir declines for
  the one where the PROBER is. **The launcher's doctor row is the
  exception to both declines** (`ConfigFile.PreSetup`, read through
  `ungraded`; config-file keeps `problem()` and still warns). The menu
  reads any stat error as "not installed", so over another user's
  install, the root-owned dir a `sudo bridge init` leaves, it offers
  Setup, and this row exists to preview Setup's preflight. That preflight
  looks nothing up and FAILs the directory and the held default ports as
  this user. This fix's first draft declined config-dir there too, so
  beside #1022's "not checked" ports the row read "all clear." while Setup
  refused (measured on dido); a Gemini consult caught it.
  `TestMenuDoctorPreviewsSetupOverAnInstallThisUserCannotRead`
  drives both and requires the same lines. A wrong-user `bridge doctor
  --config` run now ends "all clear." (13 ok, 4 warn, 0 fail), as the
  footer does whenever nothing FAILs, below config-file's warn saying the
  install was not graded. The same consult proposed rewording the footer
  for every run with warns, which changes every report. That was not taken
  here.

- **`bridge doctor`'s write probes make a file of their own,
  `.doctor-probe-*`, and remove exactly that one (`writeProbe`)**
  (2027-01-02). Two checks ask whether a directory takes a file: config-dir's,
  and the one of Windows's Startup folder (`probeWritable`). Both made and
  removed a file of one fixed name. `os.CreateTemp` takes a new name each time
  and refuses one that is taken, so whatever stands in the directory stays as
  it is, and the probe's file goes after an error too. config-dir still writes
  five bytes and counts a failed write or close as "not writable";
  `probeWritable` writes nothing, as before.
  **The random name is in no message.** It differs at every run and names
  nothing that is left to look at. `withoutProbeName` hands on the cause
  alone, and the check names the directory. A doctor that is killed in between
  leaves one `.doctor-probe-<number>`, which can be deleted.
  (`TestTheWriteProbesLeaveWhatStandsInTheDirectory`,
  `TestTheWriteProbesWaitOnNoNamedPipe`,
  `TestAWriteProbeThatFailsSaysSoAndLeavesNoFile`,
  `TestTheConfigDirProbeWritesItsFiveBytes`.) The record is
  `ops/engineering-log/2027-01/2027-01-02-root-runs-and-limits--fix-root-runs-and-limits.md`.

- **…and over a config that is there and does not load, init recognises
  the bridge it replaces by the pid file in the data dir it WRITES, and
  only where the probe SEES that bridge on the port** (#1027).
  `withExistingInstallDeps` returned early on any load error, so the
  preflight graded 7788 / 7789 with no pid file: a bridge live on its
  defaults whose config then broke FAILed both port checks, and `bridge
  init --yes --force`, the run that replaces that config, refused (#1022
  measured it). A public re-init refused in the second pass instead,
  because "changed" was measured against init's defaults and #970 clears
  the pid for a changed port (since 2026-09-28 the preflight grades a
  public re-init's own ports there, the bullet after #970's, in this
  mode). init always writes `<dir>/data` and serve
  records `<dataDir>/server.pid`, so the bridge the re-init replaces is
  known without its config wherever the data dir did not move. That pid
  file is wired with `doctor.Deps.OwnPIDPortsUnknown`, which confines the
  "is it us?" ladder to ATTRIBUTION (`checkChosenPort`): a held port is
  excused only when the probe sees the recorded pid listening on it.
  **Liveness, the uid arm and a failed probe excuse nothing there**,
  because no config says which ports that bridge binds: an install that
  had moved off the defaults (because something else holds 7788, say)
  has a live bridge on its own ports while another process holds the one
  init writes. With the full ladder behind that pid file the re-init
  saved `:7788` without a word, and the restarted bridge died on `bind:
  address already in use` (row B on dido, with and without lsof): #970's
  defect. The second pass keeps that pid file rather than clearing it
  (though since 2026-09-28 no port of the run reaches it there). **A
  MISSING config stays a first install**, with no pid file: nothing there
  shows an install, and a leftover pid can be stale or recycled (a Gemini
  consult agreed). **Attribution does not depend on lsof on Linux**:
  where none resolves, `isPIDListeningOnPort` reads the listener's inode
  from `/proc/net/tcp{,6}` and looks for it among `/proc/<pid>/fd`'s
  `socket:[N]` links (`pidListensOnPort`), the tables lsof itself reads.
  Without that, a host with no lsof refused the bridge's own port that a
  host with lsof accepted (NC-F, one set of facts, two verdicts). Its
  limits are lsof's: another user's process, or a `cap_net_bind_service`
  binary (dumpable=0), keeps its descriptors from a non-root observer, and
  the refusal's hint names the recorded bridge and, where the probe could
  have missed it, says to stop it first (the next bullet, #1028).
  **An ok is not proof of attribution**: on Linux the uid arm answered ok
  for a test's own listener until #1030, so `TestPortCheck_OwnPIDMatches`
  asserts the "bound by our own bridge" summary; with the `/proc` path
  removed it had passed on the uid arm.

- **…and a live recorded bridge the probe did not see is explained by what
  the probe SAW, never by the one case the arm was written for** (#1028).
  #640's liveness arm said "pid attribution blocked — capability-bound
  binary" on its ok line, and blamed `cap_net_bind_service` and dumpable=0
  in its warn hint, for every live recorded pid the probe did not name,
  and `checkChosenPort`'s refusal gave the same capability as its example.
  Measured on main, that is true of one shape, a bridge granted the
  capability. It was printed for a bridge running as another user (dido,
  both images; the Mac, where lsof run without root lists only that
  user's processes), for a port whose holder lsof had just NAMED, and on
  macOS and Windows, which have no such capability. The case reported, a
  plain bridge in the no-lsof image, already read "bound by our own
  bridge" since #1027's `/proc` attribution. `isPIDListeningOnPort` now
  returns an `ownerSighting` beside found and the error, written by the
  probe that looked (`lsofSighting`, `procSighting`,
  `listenerTableSighting`): what it saw, what it cannot see as this user
  (`blindSpot`, per platform: another user or group, or dumpable=0, on
  Linux; another user, for lsof on macOS; nothing on Windows, whose
  listener table carries every listener's pid), and whether what it saw
  RULES THE PID OUT. Only a probe that saw everything there was to see
  may: Windows' listener table, or `/proc` reading every one of the pid's
  descriptors against every socket table. **Never lsof**: it lists only
  the processes this user may inspect, so naming another holder does not
  exclude a hidden bridge listening on the same port at another address,
  and a socket table that is there and did not read leaves the pid
  possible as well (both CodeRabbit on #1028, the second by a flag rather
  than the error it proposed, which would have moved a verdict). The ok
  summary gives the account. Both hints say to stop the holder when the
  pid is ruled out, and keep the hedge and the blind spot when it is not;
  the zero `ruledOut` is the hedge, the safe fallback for a probe that sets
  nothing. **#1028 left the verdicts untouched, and pinned them apart from
  the text**: `TestPortVerdictsDoNotDependOnTheAccount` walks both ladders
  over every lsof answer and passed on main before the accounts existed,
  and `TestPortVerdictsReadOnlyRuledOutFromTheSighting` (then
  `…IgnoreTheSighting`) feeds every kind of account through
  `ownerProbeFunc`, a ruled-out one included. Only Windows and Linux make
  one for real, so without the seam a verdict keyed on it passed every
  test on a Mac (NC6). Since #1029 one verdict reads the sighting, and the
  two tests pin that it reads `ruledOut` and nothing else. #1021's rule,
  that a missing tool may explain a verdict and never decides one, has a
  second half: **the explanation is the one the probe established.** Root
  gets no blind spot, because inside a Docker container it lacks
  CAP_SYS_PTRACE and "root sees everything" is false too. #1028 found one
  ok wrong and left it for its own change, which is the next bullet.

- **…and a live recorded bridge the probe RULES OUT is not ours on that
  port, so the port FAILs** (#1029). The uid arm (#640) answered ok on
  Linux for a held port whose listener runs as this user, whenever the
  recorded pid was alive and the probe had not named it. It exists for the
  capability-bound bridge, whose descriptors no unprivileged probe can
  read, and it answered the same way for a port ANOTHER process of this
  user holds. #1028's row L4 is that shape: a bridge still running on its
  old ports, with its config edited to a port something else holds. It
  read ok, `bridge doctor --config` exited 0, and the restart could not
  bind, which is #970's defect in the ordinary ladder. The sighting
  already says when what the probe saw excludes the pid (`ruledOut`):
  `/proc` read every one of its descriptors and none is a listener on the
  port, or Windows' table names every listener and the pid is not among
  them. Such a pid holds no listener on that port on any address, so
  `checkPort` FAILs it, AHEAD of the uid arm. That is the fact the
  no-live-pid branch below it already FAILs, and `checkChosenPort` already
  refused a ruled-out pid. **FAIL, not warn**: `bridge doctor` exits 1
  only on a FAIL (a warn prints "all clear." and exits 0), and `bridge
  init`'s preflight refuses only on one. A warn would have fixed the
  wording and not the defect. On main, the re-init over L4 saved the held
  `:7788`. **A missing tool must not decide it, so on Linux the probe asks
  `/proc` after lsof** (`procSecondOpinion`). lsof lists only the
  processes this user may inspect, so its miss never rules a pid out, and
  keyed on `ruledOut` alone (NC3) L4 FAILed where lsof is absent and
  passed where it is installed. After a CLEAN lsof miss the probe reads the
  recorded pid's descriptors through `/proc`, under the kernel check
  lsof's readlinks meet. A match is a match, a ruling-out is joined to
  lsof's account, and anything else leaves lsof's account as it was. A
  failed lsof asks nothing more. On dido, L4 and L5 now FAIL in both
  images where main let both through (an ok and a warn, both exit 0), the
  capability-bound L2 keeps its ok,
  and root in a container (no CAP_SYS_PTRACE) rules nothing out. **Two
  shapes stayed open.** One, L4 over a capability-bound bridge (the NUC's
  shape, row L6), is closed by the next bullet (#1030). The other, L4 on
  macOS (row ML4), is closed by the last bullet of this chain (#1034),
  and NOT by the pid's uid, which this sentence proposed until
  2026-09-26: an lsof a sandbox blinds exits 1 as a clean miss does, and
  the uid rule FAILed a sandboxed doctor's own bridge. **A test that
  records a pid of its own choosing forces what the probe says about it**
  (`procOwnerFunc`, `withUnattributedMiss`). On Linux, pid 4242 may be a
  readable process of the test's own user, and Windows' table rules it
  out, so a test left to the host was grading a different arm. **And it
  records `standInPID`, never a literal** (2026-09-29, backlog B106):
  4242, or 4243 when the test binary is 4242. Every such test binds its
  port in the test process, so a probe left to the host names that
  process as the holder, and where it IS the recorded pid the check
  answers "bound by our own bridge": a freshly booted macOS CI runner
  handed out pid 4242, and `TestPortCheck_DeadPIDStillFails` and a
  `TestChosenPortIsExcusedOnlyByTheRecordedBridgeSeenListening` row, which
  left the probe to the host, failed that way (a no-lsof row would have on
  Linux; main as pid 4242 in a pid namespace fails all three). Left to the
  host, the dead-pid test was also blind on Windows, whose table rules the
  stand-in out: a `checkPort` that ignored liveness still FAILed its port.
  `TestStandInTestsHoldWhenTheStandInIsThisProcess` finds every test that
  reaches `standInPID` in the source, runs them in a child whose stand-in
  is its own pid, the collision on every run, and refuses a
  `writePIDFile` given a pid literal. **A pid a scripted lsof lists as
  ANOTHER process dodges the stand-in too** (`otherThanStandIn`): that
  child can be pid 1305, and with the stand-in at 1305 the fixed "other"
  pid named the recorded bridge, failing the lsof-account tests
  (CodeRabbit on #1115).

- **…and a bridge no probe can read is ruled out by the port's OTHER
  holders, and the uid arm answers only for a listener no readable
  process holds** (#1030). Row L6, #1029's open shape: a bridge granted
  `cap_net_bind_service` runs with dumpable=0, so as its own user
  `/proc/<pid>/fd` is root's and EACCES, and nothing rules it out. With
  it live on its old ports and its config edited to a port ANOTHER
  process of the same user holds, the uid arm answered ok for that
  process's listener (`… lsof lists pid 579 listening on this port`),
  `bridge doctor --config` exited 0 and the restart could not bind, in
  both dido images. **The census**: where the recorded pid's descriptors
  do not read in full, `procSighting` walks every `/proc/<pid>/fd` this
  user CAN read (`socketHolders`), and every socket listening on the
  port held by one of them, other than the pid, rules the pid out
  (`heldByOthers`, now `listenersNotOf`'s first half), so #1029's arm
  FAILs it. An inode names one socket, and a listener of the pid's own is
  held by it alone, which nothing here reads, so it would have no holder. **The one shape a census cannot
  see is a socket the pid SHARES with a readable process, and the bridge
  shares none**: every listener is its own `net.Listen` (close-on-exec),
  it consumes no inherited fd (`internal/supervision` only READS
  `LISTEN_FDS`), hands none on, and `pidfd_getfd` on a dumpable=0
  process needs CAP_SYS_PTRACE. Windows' listener table rules out on the
  same terms, since a duplicated socket keeps the binder's pid. **Adding
  socket activation or a listener handoff to the bridge breaks this
  premise; revisit the census in the same change.** A listener with no
  readable holder (another user's process, root's, io_uring, another pid
  namespace) left the pid possible here, as a table that did not read
  still does; the next bullet rules it out by the uid that created it.
  Root in a container without CAP_SYS_PTRACE lists every fd directory
  and reads no other uid's link, so the holders change nothing for it
  (R6 stays a warn).
  **The uid arm** (`hiddenListenerOf`) now needs both marks of that
  bridge: the listener was created by this uid, AND no process this user
  can read holds it. One a readable process holds is that process's. The
  census could not rule out where another listener has no readable holder
  (L6m: another user's `[::1]:7788` beside the same-user holder), and
  there the old arm said ok. It was a warn after this change, exit 0, and
  FAILs since the next bullet's. **Both halves are
  needed, and the census is the one that fixes L6**: with it disabled
  (NC1) L6 reads warn, exit 0, from the refined arm alone. **Every
  pid-numbered `/proc` read first checks `/proc/self` against `getpid`**
  (`procOfAnotherPIDNamespace`, proctest's rule): under another pid
  namespace's `/proc`, `<pid>` is some other process, and the recorded
  bridge can be a "holder" under another number (a Gemini consult called
  the guard necessary). **The uid arm deliberately skips that guard**: it
  reads no pid, and a `/proc` whose socket tables read at all is this pid
  namespace's or an ancestor's (`/proc/net` is `self/net`), which omits no
  process of this one. Measured on dido: under `nsenter -m` into a
  container both tables are unreadable, and under `unshare --pid --fork`
  the ancestor `/proc` lists every host process. CodeRabbit proposed the
  guard there, and it would only turn L2 into a warn. **The walk is cheap**: 1.1 to 1.8 ms as a user
  over dido's 290 processes, 11 to 15 ms as root without
  CAP_SYS_PTRACE. **A test stands the bridge in without setcap**:
  `prctl(PR_SET_DUMPABLE, 0)` in a re-run of the test binary gives the
  same root-owned 0500 fd directory (measured), so CI runs L2 and L6 on
  the real kernel (`hidden_bridge_linux_test.go`). **A holder this user
  cannot read** (L7, another user's; root's daemon on the NUC is this
  shape) still warned, exit 0, until the next bullet.

- **…and a listener another UID created is not the bridge's, so a
  holder this user cannot read FAILs too** (#1032). Row L7, left by
  #1030: the capability-bound bridge live on its old ports, its config
  edited to a port held by a process of ANOTHER user, or by root's
  daemon (L7z, the NUC's likelier shape). No readable process holds that
  listener, so nothing ruled the bridge out: `bridge doctor --config`
  warned, exit 0, `bridge init --force` saved the port, and the restart
  could not bind (dido, both images, and as root: R7). **The census's
  second half** (`listenersNotOf`): a listener no readable process holds
  is another's when the uid that created it, the tables' uid column, is
  not the recorded pid's fsuid, the FOURTH value of `Uid:` in
  `/proc/<pid>/status` (`pidFSUID`, read behind the `/proc/self` guard,
  NC4). That file reads where the pid's descriptors do not (dumpable=0,
  to its own user and to container root). **The fsuid, not the real or
  effective uid**: a socket is stamped with its creator's fsuid
  (measured: root that called `setfsuid(1234)` and listened shows
  `Uid: 0 0 0 1234` and row uid 1234), and only `fchown` re-stamps one.
  **The premise is the bridge's, checked in the binary, not the
  source**: no setuid-family call, `AllThreadsSyscall`,
  `ParseUnixRights` or `net.FileListener` is linked into the linux build
  (`go tool nm`), nothing fchowns a socket, and every thread carries the
  leader's creds (one distinct `Uid:` line across 16 to 20 threads).
  **Adding a privilege drop, `setfsuid`, socket activation or a listener
  handoff breaks it; revisit the census in the same change.** **No
  special case for the overflow uid**: both files render a uid through
  the reader's user namespace, so DIFFERENT values always name different
  uids, 65534 included, and only EQUAL ones are ambiguous (two unmapped
  uids both render 65534), which `createdByAnother` never counts as
  another (measured in two user namespaces on dido; treating 65534 as
  unknown turned two correct rulings-out into warns, NC7). A readable
  holder is named ahead of a creator uid, since it is what an operator
  stops. **hidepid=1 or 2 hides a dumpable=0 process's status from its
  own user too**, so L7 stays a warn there (measured, with a hidepid=0
  remount as the control). A pid file naming a recycled pid of another
  user now FAILs a port whose listeners that uid did not create, the
  trust #1029 already gave a recycled pid of the same user (P7a, P7b).
  A hidden holder of the bridge's OWN uid (row L6h) was left open here;
  the next bullet closes it wherever that holder runs in another
  cgroup. The L7 kernel test takes root (it runs the holder,
  the bridge and doctor as two other uids), so it runs on dido and skips
  in CI, where the fixture tests carry the rule.

- **…and a listener created in a cgroup that does not nest with the
  bridge's is not the bridge's either, so a hidden holder of its OWN uid
  FAILs too** (#1033). Row L6h, left by #1032: the capability-bound bridge
  live on its old ports, its config edited to a port held by ANOTHER
  hidden process of the same uid (a second capability-bound binary of the
  service user in its own unit, one of its processes in another group,
  one in a container, or one hand-started from another login). No
  readable process holds that listener and it carries the bridge's uid,
  so the uid arm read ok, `bridge doctor --config` exited 0, `bridge init
  --force` saved the port, and the restart could not bind (dido's host,
  the real binary in systemd units, a container and two SSH sessions,
  with lsof and without). **The census's third accounting**
  (`cgroupsNotOf`, after the readable holders and the creator uids): the
  kernel's socket diagnostics (`NETLINK_SOCK_DIAG`, what `ss --cgroup`
  reads, `listenerCgroups`) give the cgroup each listener was created
  in, to any user and for root's sockets too, as the id of that cgroup's
  directory on the cgroup2 mount (its inode: 60 of 60 on dido, equal to
  `name_to_handle_at`'s id), and `/proc/<pid>/cgroup`, readable where a
  dumpable=0 process's descriptors are not, the one the bridge runs in.
  **A socket keeps the cgroup it was created in**: the kernel commit
  that added the attribute (6e3a401fc8af, Linux 5.8) says so, and a
  holder root moved to another unit still reported its first. So a
  listener created in a cgroup that neither is the bridge's, contains
  it, nor sits below it is another process's, **given the premise**: the
  bridge creates its listeners in the cgroup it runs in and never moves.
  Nothing in it writes `cgroup.procs` or asks systemd to move it, and
  **systemd moves no running service** (systemd 259: a `Slice=` edit plus
  daemon-reload left the process in place until a restart); root does,
  and a bridge moved to another cgroup after it listened FAILs its own
  port (row CM, the hint naming both cgroups), while one moved into a
  child of its own nests and stays ok (CMd). **Adding socket activation
  (systemd creates the socket in the `.socket` unit's cgroup), a
  listener handoff, threaded cgroups or a self-move breaks it; revisit
  the census in the same change.** **Nesting counts nothing**, in either
  direction: 5.8 to 5.14 (and 5.10.y before 5.10.226) stamp every new
  socket with the ROOT cgroup once net_cls or net_prio v1 tagging is in
  use (8520e224f547), and threads in threaded cgroups or a delegated
  subtree put a process's own sockets below its cgroup. **Nor does
  anything this process cannot see**: no attribute (before 5.8, or no
  `CONFIG_SOCK_CGROUP_DATA`), hidepid, a v1-only host, a path outside the
  mount (`/../x`, how a container renders a host cgroup; `unifiedCgroup`
  refuses it BEFORE it is joined onto the mount point, which would climb
  out of it, NC10), a deleted cgroup, one past the walk's budget of 4,096
  directories. So in a container, where every process shares its one
  cgroup, nothing changes. The kernel ends a dump it refuses with
  `NLMSG_DONE` carrying a negative errno, not with `NLMSG_ERROR`
  (captured), and the parser reads that status; its tests run on every
  platform against datagrams captured from a real kernel in a container's
  own network namespace, so no host address is in them. **Still open: a
  hidden holder in the bridge's OWN cgroup** (row C6s: a second process
  the bridge's unit starts, one started from the same login session, any
  process of the bridge's container). The runbook's answer is the moved
  port's own line: the running bridge is still on the old port, so
  anything but `free` on the new one is another process. The root-only
  kernel test makes two cgroups under its own, so it runs on dido's host
  and skips in CI and in containers (read-only cgroupfs); the kernel-fact
  tests (`listenerCgroups` against a real listener, a dumpable=0
  child's `/proc/<pid>/cgroup`) run as any user wherever a cgroup2 mount
  holds the test's cgroup (measured in both dido images, as uid 1000 and
  as root).

- **…and on macOS a live recorded bridge that lsof lists listening
  elsewhere is ruled out by that LISTING, never by its uid** (#1034). Row
  ML4, left open by #1029: nothing on macOS set `ruledOut`, so a bridge
  live on its old ports, its config edited to a port another process holds
  (1Password's, this user's; or root's Tailscale extension, row ML7),
  warned, `bridge doctor --config` exited 0, and the restart could not
  bind. After lsof's clean miss the probe now asks lsof for the recorded
  pid's own TCP listeners (`lsof -nP -a -p <pid> -iTCP -sTCP:LISTEN -F n`,
  `portowner_darwin.go`), the macOS twin of Linux's `/proc` read, through
  the same seam (`procOwnerFunc`, which takes the context now, since this
  look runs lsof) and the same merge (`procSecondOpinion`). Listeners, none
  on the port, rule the pid out (`ownListenersSighting`): XNU's check
  (`proc_security_policy`) is made per process, not per descriptor, so a
  pid lsof lists at all is one whose descriptors it read. One on the port
  is a match. Nothing listed says nothing, which is what M1 (a recorded
  pid of root's, to a user), a recorded pid with no listener (M2, a
  recycled pid), a bridge of another user and a blinded lsof all look
  like, so they stay warns. **Not the pid's uid** (`kern.proc.pid`), which
  the #1029 bullet proposed: lsof as uid 501 read all 614 processes of
  effective uid 501 and none of the other 211 (a later census: all 91
  app-sandboxed and all 107 hardened-runtime ones), but an lsof a sandbox
  denies `process-info-pidinfo` or `-pidfdinfo` (an App-Sandbox terminal's,
  an agent's) exits 1 with no output and nothing on stderr, byte for byte
  a clean miss, and the uid rule then FAILed a sandboxed doctor's own
  bridge on its own port, "stop the process that holds the port" about the
  bridge's own listener (NC3b; `TestABlindedLsofRulesNoBridgeOut` pins it).
  **Not `netstat -anv`** either: run by a Go process, from a shell or as a
  launchd job, it printed no TCP row at all, so #1028's note that it names
  every listener's pid without root holds only where a shell runs it.
  **The `-a` is load-bearing**: without it lsof ORs `-p` with `-iTCP` and
  prints every process's listeners beside all of the pid's files, which
  the reader refuses by its pid check (NC2), so a missing `-a` costs the
  ruling-out and never invents one; any name the reader cannot parse voids
  the whole listing for the same reason.
  `TestPortCheckFailsAPortTheLiveBridgeListensBeside` records a child that
  listens and FAILs on all three platforms; the tests that record the `go
  test` parent, which holds no listener, still warn on macOS
  (`parentListens` skips a run whose parent does listen).

- **`configuredPort` asks what an address NAMES; `splitHostPort` asks what
  can be DIALED, and they differ on exactly port 0.** `config.validatePort`
  accepts 0 (the OS-picks-an-ephemeral-port mode every `:0` fixture uses),
  but `splitHostPort` folds it in with a parse failure and both Deps
  assemblies seed the DEFAULTS — so such an install was graded on 7788/7789,
  ports it does not use and which are usually free, and a re-init aborted
  when something else held 7789. `checkPort` has always had the honest
  answer (`"no port set"`, warn, non-blocking); it never received it. Every
  spelling of zero, because `validatePort` runs `Atoi` and `"00"` is as
  legal as `"0"`. `autoStartProbeTarget` is the same question for
  `spawnNowOrWarn` — extracted because the other branch starts a real
  detached process, so the behaviour otherwise has no test at all.

- **A doctor hint is read by an OPERATOR, so no string in `internal/doctor`
  names a `Deps` field** (2026-09-28). Three hints were notes for whoever
  calls the package, and each reached operators, measured with the real
  binary: `pass Deps.port-apiPort` under "no port set" for every config or
  init flag naming `:0` (the answer the bullet above says `checkPort` "has
  always had"), `pass Deps.DataDir so doctor can inspect cert state` on
  EVERY `bridge doctor` run before `bridge init`, and `pass Deps.ConfigDir
  …` on one with no home directory. Each is a sentence about the install
  now (`portZeroHint`, `noConfigDirHint`), severities unchanged there; the
  tls-cert one, `noDataDirHint`, went with its warn on 2026-09-29, when
  the pre-init report learned to grade init's data dir (the doctor bullet
  on it, below). `TestNoStringInThisPackageNamesADepsField` walks the package's
  string LITERALS by AST, so the docblocks that discuss the fields are not
  read, and a hint built from pieces (`"pass Deps."+name+"Port"`) is caught
  by its first; a floor of files and literals keeps a sweep that read
  nothing from passing. A caller's mistake (a zero `Deps`) and an operator's
  choice (`:0`) arrive at the same branch, and only the operator reads the
  report.

- **`bridge init` decides every refusal BEFORE it writes `bridge.yaml`, and
  keeps what an install already has: its TLS pair and a public install's
  admin ACCOUNT** (#1038). A public `--force` re-init over a public install
  saved the config, kept the cert, and then exited 1: `MintInitial` refuses
  a store that holds an account, and initCmd asked the store only after
  `Save`. So every public re-init that rewrote the config reported a
  failure about an install it had already changed, and never reached the
  service install or the footer (#1027's row C). **Re-running init is not
  a request to rotate**, for the password as for the cert; `bridge admin
  reset-password` is. So
  `keepOrMintAdminCredentials` keeps the account and SAYS so, in a box that
  names it, and mints only into a store with no account (no file, or an
  empty one). **Don't mint over a store that does not load** (that destroys
  what the file still holds, and serve refuses the same file), and **don't
  keep silently**: an operator expecting the "shown ONCE" box goes looking
  for a password that was never made. The store (`openInitAdminAuth`) and
  the TLS pair (`LoadOrGenerateWithOptions`) are both READ before `Save`,
  and each refusal says the config was NOT changed. The preflight's
  tls-cert FAIL covers a broken pair only when it runs. A new check init
  can refuse on goes before `Save` too; after it, only the mint's own write
  and the service install may fail. **Which pair is kept, and what else a
  rewrite keeps, is the next bullet's**: this one said "the data dir's
  only" until 2026-09-27, an open defect #1038 measured and left.
  `TestInitPublicReinitKeepsTheAdminCredentials`
  compares every file byte for byte and verifies the first run's password,
  because an exit-code test also passes a "fix" that rotates. The other
  defect found there: `box()` cuts a line longer than its 51-column body in
  the middle, and the "shown ONCE" box printed `The plai... is not stored
  anywhere.` on every public install
  (`TestAdminCredentialBoxesAreNotTruncated`).

- **A rewrite replaces the SETTINGS, never the INSTALL.** `bridge init
  --force` (or "Overwrite? y") keeps `dataDir`, `tlsCertPath` and
  `tlsKeyPath` always, a loopback install's `customEndpoints` on a loopback
  rewrite, and `libraryRoots` when the run names no `--library` (#1040),
  and `libraryName` when it names no `--name` (#1041), and `listenAddress`
  and `adminAddress` when the run names neither address flag and the
  posture does not change (backlog B125), a public install's `adminAddress`
  only while the same side ends its console's TLS (backlog B1875). It
  built `bridge.yaml` from `baseConfig` and the flags and kept nothing.
  Measured with the real binary: a config naming its pair outside the data
  dir lost it, init minted a new one there and printed it as "Stable across
  restarts", and `bridge serve` then presented `13:BE:B2:…` to devices that
  had pinned `04:AF:CB:…` (read off the socket); a config naming another
  `dataDir` was pointed back at `<dir>/data`, stranding its `tokens.json`; a
  config with a misspelt key lost its pair the same way; `customEndpoints`
  vanished, and iOS replaces its alternates with `/v1/health`'s on every
  fetch (`BridgeEndpointSelector.update`), so every device lost that route;
  a public rewrite without `--library` wrote `libraryRoots: []`. **The rule
  is who could give a value back.** The pin and the tokens only a re-pair
  restores, so they are kept always. The endpoints and roots, which init
  never asks for, are kept where the run writes nothing in their place: a
  `--public` rewrite writes the domain's endpoint (a posture change starts
  from the new posture's, since the old list names the other posture's
  addresses), and a `--library` replaces the roots. The preflight grades
  only a root the run names: a kept public root may be a mount that is not
  up, `checkLibraryRoots` FAILs a missing one, and public init must not
  need the mount (init's public-mode note). **So is the name, where the
  run names none** (#1041), in either posture, since a name names no
  address. The hostname a run without `--name` took is only init's guess
  for a first install: measured, `My Library` became `Macbook.local` in the
  file, in `/v1/health` (unauthenticated) and in every new pairing QR's
  `name=`, the name a newly paired phone takes, and the interactive prompt
  offered the hostname as its default over the install's own. The prompt
  offers the install's name now, `--name` replaces it, and the kept list
  shows it only where a first install would have taken another, so the
  rewrite of an install named for its host prints nothing. **A config
  giving no name, or a blank one, keeps none** and takes the hostname, as
  before: `Load` serves it `DefaultLibraryName` (a blank one only since
  #1042: before it, `Load` served a blank name as written; blank means blank
  to `config.TrimLibraryName`), a fallback nobody chose,
  and keeping that listed it as kept from a config that never held it (a
  Gemini consult caught the first draft doing so). Don't default the name
  in `readPriorInstall` the way it defaults `dataDir`, whose `Load` default
  is init's own. The rest (features and cadences) is the documented
  overwrite. The ports are kept when the run names neither address flag
  and the posture does not change (a public console's has one more
  condition, below), read from the file and defaulted as
  `Load` defaults them (the admin address only on a loopback install). A
  posture change writes the new posture's ports. Naming either flag writes
  that address and the posture's address for the one it does not name, so
  a run that names only `--listen-address` still resets the admin address.
  A script that re-runs `bridge init --yes --force` expecting `:7788`
  keeps the old port. `printKept` lists an address only when a first
  install of this posture would have written another, so a default-port
  rewrite says nothing. **A public install's console keeps its address only
  while the same side ends its TLS, the bridge or a proxy** (2026-12-29,
  backlog B1875). The two kinds have defaults of their own, for the reason
  `initAddresses` gives: `0.0.0.0:7789` where the bridge ends it, and
  `127.0.0.1:7789` where a proxy does. A rewrite that names no address and
  moves the TLS from one side to the other gives the console the address a
  first install of its new kind gets, whatever port the old one was on, as
  a posture change does: the address the documentation names, and no port
  carried over to a host it was not chosen for. The API's address is kept
  both ways, so the comparison is the console's alone
  (`addressesARewriteKeeps`). In the early return above it, it would give up
  the API's as well. It is asked of a public run only: a loopback run writes
  no proxy setting, and a stray `--admin-tls-proxy` must not cost its
  console the port. Both addresses are final before the preflight, which so
  asks for the new one, on its new host, and they reach the file with the
  proxy setting in the one locked save. After that save the run names the
  new address (`warnConsoleAddressMoved`), since a proxy, a firewall rule or
  a bookmark can point at the old one. It names the old one by its port
  alone, and only where it is an address the bridge would bind
  (`config.ValidateBindAddress`): the file it was read from has passed no
  check, so it can be any text, and `configuredPort` takes a number past the
  last port. **Where the console's default is on the port of the address the
  API keeps, the run ends before the preflight and before anything is
  written** (`refuseConsoleOnTheAPIsPort`, exit 1, `--skip-doctor` or not):
  the port checks take the two one after the other and pass both, and the
  bridge may then not start. It asks only where this rule chose the
  console's address, and compares the numbers alone. An API and a console on
  two addresses may share a port on purpose, so a run that names both goes
  through, and no other run is asked. It goes by whether the console moved and
  not by the old address, which a public install's file can leave out. The
  proxy setting's variable,
  `BRIDGE_DEPLOYMENT_ADMIN_TLS_TERMINATED_BY_PROXY`, wins over the file at
  each start. Where it says a proxy, a rewrite to the bridge's own TLS leaves
  the console answering plain HTTP, so nothing moved and the console keeps its
  address, rather than get the one other machines reach (`consoleTLSMoves`,
  `config.AdminTLSProxyFromEnv`). Where the file names no address to keep, it
  gets the one for a proxy. A rewrite to a proxy moves it whatever the
  variable says. **Don't keep a public console's
  address where the run moves its TLS between the bridge and a proxy (it
  gets its new kind's default, the API keeps its own), ask that of a
  loopback run, print the old address but for its port, or save where that
  default is on the port the API keeps.**
  (`TestTheConsolesAddressFollowsTheProxySetting`,
  `TestTheAPIsAddressStaysWhereTheConsolesFollowsItsTLS`,
  `TestTheConsolesAddressStaysWhereItsTLSDoes`,
  `TestAnAddressFlagStillWinsWhereTheConsolesTLSChanges`,
  `TestTheConsoleKeepsItsAddressWhereTheEnvironmentKeepsItsProxy`,
  `TestARunThatKeepsTheConfigKeepsTheConsolesAddress`,
  `TestALoopbackRewriteKeepsTheConsolesAddressWhateverTheProxyFlag`,
  `TestARewriteNeverPrintsTheConsolesOldAddress`,
  `TestThePreflightAsksForTheConsolesNewAddress`, on Linux
  `TestInitAsksForTheConsoleWhereItsNewTLSPutsIt`, and
  `TestAConsoleThatWouldGetTheAPIsPortRefusesTheRewrite`. The record is
  `ops/engineering-log/2026-12/2026-12-29-b1875--fix-b1875-console-address-follows-proxy.md`.)
  **A kept endpoint
  that names the port the rewrite moves the API off is kept, and named in
  a warning** (`warnKeptEndpointsOnAMovedPort`, 2026-09-29, backlog B61):
  measured, an install on 127.0.0.1:X listing `https://nas…:X`, rewritten
  onto :Z, kept it without a word, and the restarted bridge's `/v1/health`
  advertised it beside its :Z addresses, an alternate every device tries
  and fails over past. Since B125 an unflagged same-posture rewrite no
  longer moves the port, so the warning fires when a flag or a posture
  change does. The test's move onto `:7788` is an explicit
  `--listen-address`. An endpoint names a port by its own or by its
  scheme's (443, 80); `:0` names none. **Never drop or rewrite it**: the
  endpoint is the operator's word for what reaches the bridge, its port may
  be a router's or a proxy's (the endpoint-synthesis rule under The wire
  contract is the same fact), and a forward from it is right again once
  pointed at the new port. **Read what is kept from the FILE
  (`readPriorInstall`), never through `config.Load`**: Load applies
  `BRIDGE_*`, so keeping its values writes the caller's environment into the
  YAML (`writeAutoInitConfig`'s rule), and its unknown-key refusal would cost
  a misspelt-key config (#1027's row C) the pair it names. init LOADS the
  pair the saved config names through `resolveCertPaths`, which serve now
  calls too, so the fingerprint it prints is the one serve presents; over a
  config that does not load, the preflight grades that pair as well.
  **Refused before anything is written**: a config this user cannot read;
  one that does not parse, from which nothing a rewrite keeps can be read
  (**never "proceed when init's data dir holds a pair"**, #1040's first
  version: that pair being there does not make it the one the install
  serves; moving the file aside is the remedy, and init then keeps a pair it
  finds there as on a first install); one naming half a
  TLS pair (**never "keep the paths only when both are set"**, a bot's fix
  on #1040: dropping the half a config names serves the data dir's pair or
  mints one, the same pin break); and one setting
  `demo.enabled` or `deployment.managed*`, postures init never writes, whose
  rewrite dropped the demo's pinned token from every shipped app or handed a
  tenant's withheld controls to its console. That refusal names the
  controls this build knows, a fixed set, and each other entry of
  `deployment.managedControls` by its place in the list
  (`deployment.managedControls[1]: not a control this build knows`), never
  by what it holds: an entry that names no control can hold anything, and
  the refusal joined the list as written, a password pasted onto the line
  with it (B505's round 4, Codex; `managedControlsSaid`,
  `TestInitRefusalNamesAManagedControlItDoesNotKnowByItsPlace`). A fresh
  start is moving `bridge.yaml` aside, never `--force`.
  **So is the output block, whole, in either posture, a change of posture
  included** (2026-10-22, backlog B505). It says what is beside the
  bridge on this box, MPD and the player's DAC, and init asks for none of
  it, so nothing in a run replaces it; a rewrite dropped it, `output.player`
  and its binding with it. Only the unit gives the binding's serial back
  (bind reads it from sysfs and never prints it), MPD's password comes
  from MPD's own configuration, the loopback route's port is where MPD's
  queued URLs point, and `output.mpd: off` is the operator's opt-out, which
  the default would turn back on. `--force`'s help names the block beside
  the data dir and the pair. `priorOutput` reads it from the bytes the run
  read, on its own and a setting at a time: as a field of
  `priorInstallFile` a type error in it fails that struct's whole decode,
  and `refuseRewrite` refuses the rewrite about a data dir and a pair it
  could read. **Every setting it keeps holds the value Load gave it, and a
  file Load's decoder takes whole gives up Load's own block** (rounds 2 to
  4). `priorOutput` decodes the unchanged bytes with Load's own decode,
  `config.DecodeFile` (the same decoder set the same way, `KnownFields`,
  and since backlog B528 a whole number written as a fraction refused, as
  a word there is), into `config.Config`, before Load's defaults, its
  BRIDGE_* overrides, its paths and its checks, and keeps that decode's
  output block (`outputAsLoadDecodes`; the orchestrator's decision on
  round 4). So nothing the decoder reads or counts differs from Load's.
  Round 1 decoded the block's pairs in the
  file's order and kept each value that was not zero: a merge written after
  a key overwrote it (`mpd: off` was saved `on`, a serial binding replaced
  by a merged port binding), and an explicit empty or null value let a
  merged one through (Codex). Round 2's `resolveOutput` resolved the merge
  keys itself, as a copy of the decoder's rules, and the copy disagreed
  with the decoder three ways (Codex and the Claude API on round 2): it
  compared a key written as `!!binary` by its base64 text, so `{!!binary
  cGFzc3dvcmQ=: "", <<: {password: old-pw}}`, an empty password to Load,
  was saved with `old-pw`; it followed 64 merged blocks, so a password
  listed after 63 empty ones was dropped from a config that loads; and it
  dropped a setting a merged block names twice through an alias key, where
  the decoder takes the first. Round 3 decoded the block on its own with
  the decoder (`outputAsLoaded`, an Unmarshaler of yaml.v3's older form,
  whose callback decodes with the decoder at hand and returns the errors of
  that value alone), which read every value as Load does but not what
  yaml.v3 counts across the document: it refuses a document whose alias
  expansions pass 99 in 100 decodes, so a block whose merges expand aliases
  tenfold a level, beside 1,000 library roots, which Load takes, was refused
  there, fell to the certainty recovery, met the merge key and kept
  nothing, its password with it (Codex on round 3). Of the block Load
  decodes, every setting is kept but those
  `config.OutputConfig.WithoutRefused` refuses (Validate's refusals, of
  which `Problem` is the first), each named by the line of the block's own
  key that writes it, or as merged when none does; the lines come from the
  node the decoder hands the output field, read without decoding a value
  (`outputNode`). Only a file the decoder refuses somewhere, one Load
  refuses, goes further, and of it the rewrite keeps only what is certain:
  the block as the decoder decodes it on its own, when it does
  (`outputAsLoaded`; what the decoder counts outside the block can only make
  it refuse more, never read a value otherwise); else, when every key is
  text with no tag (`plainKey`), each setting a key names once, decoded on
  its own, unless refused (`outputRecovered`). A block or a setting that
  writes a whole number as a fraction decodes there as its whole part, so
  each is also asked `config.CheckWholeNumbers`, Load's check, and does not
  decode when it says no (B528: until then Load took a file holding
  `loopbackPort: 7795.5`, and the rewrite kept the 7795 it read); a key
  written more than once
  and a key output does not take are left out and named by their lines (an
  unknown key went without a word until round 3). A merge key, an alias or
  a tag among the keys, or a block that is not a mapping, keeps nothing,
  and the warning says so: which setting a value is for is the decoder's to
  say, and the decoder refused the block. So does a block the file writes
  twice, once encoded (`outputKeyLines`; written twice as it is,
  `refuseRewrite` refuses the rewrite). Every line names the setting or the
  block and a line, **never a value**: `OutputProblem`'s reason carries
  none, a key output does not take is named by its line alone
  (`warnOutputNotKept`), and round 1's warning, which quoted a refused
  `output.mpd`, put MPD's password pasted onto that line on stderr (round
  2). The refusal of a config that does not decode prints yaml.v3's error
  without the file's text (`config.ValueFreeYAMLError`, round 3). A player
  block never fails, and one this release cannot read is kept as written.
  `printKept` lists each kept setting, the password as "set (not shown)"
  and the player by whether it is enabled and its binding's kind. **Don't
  drop the output block, and don't read it as a field of
  `priorInstallFile`.** **Don't read the output block apart from the file
  when the whole file decodes: keep Load's own decode, and of a file the
  decoder refuses keep only what is certain; don't print a refused
  setting's value, or a managed control this build does not know.**
  (`TestInitRewriteKeepsTheOutputBlock`,
  `TestInitRewriteKeepsAPlayerBlockThatDoesNotReadAsWritten`,
  `TestInitRewriteDropsAnOutputSettingThatDoesNotReadAndSaysSo`,
  `TestInitRewriteKeepsWhatTheOutputBlockLoadedWith`,
  `TestInitRewriteResolvesMergesBesideASettingItCannotKeep`,
  `TestPriorOutputResolvesMergeKeysAsLoadDoes`, whose whole-config shapes
  put 1,000 library roots, 200 custom endpoints and 100 upstream servers
  beside the block,
  `TestInitRefusalOfAConfigThatDoesNotDecodeQuotesNothingOfIt`,
  `TestInitRefusalNamesAManagedControlItDoesNotKnowByItsPlace`, and
  `TestPriorOutputOfAFileTheDecoderRefusesElsewhere`, which puts a
  misspelt top-level key beside a merged block the decoder takes alone,
  kept as Load decodes it once the typo is put right, and beside Codex's
  alias-heavy block, of which nothing is kept: since round 4 gave every
  file that decodes Load's own block, its fixtures are the only ones that
  reach that reading (the Claude API on round 4; the test, round 5); and,
  since B528, a fraction in `scanIntervalSec` beside a block kept whole,
  and the fraction rows of the rewrite tables, a `loopbackPort: 7795.5`
  not kept and a fraction in a merged block, which keeps nothing.)
  **So are the enrich block's two base URLs, each on its own, in either
  posture** (2026-11-08, backlog B761): each names the mirror the operator
  set up, with any credential it carries, and init asks for neither. A base
  Load takes that is not the default (`config.DefaultMusicBrainzBaseURL` and
  `DefaultCoverArtBaseURL`, held to the enricher's own by
  `TestEnrichBaseDefaultsAgree`) is kept as Load keeps it, trimmed and with
  no trailing slash; one written empty, or as the default, is written as no
  key, as a first install writes it. `priorEnrich` reads each from the
  file's bytes on its own, never through Load, so no variable's value
  reaches the file, and a base beside a sibling or a switch that does not
  read is still kept. Load's own check, called through config
  (`config.NormalizeEnrichBaseURL`), decides what is refused: a base it
  refuses, or one that does not read as text, is not kept, and the run
  names it by its line with a fixed reason, never its value (the check's
  own words name the value's scheme and host). `warnEnrichNotKept` says
  what each kind costs (a switch not kept is on now; for a base not kept
  the default is used now), and the block's own line names both kinds.
  `printKept` lists a kept base whole only where it carries no user
  information, query or fragment, each of which can carry a credential
  (B54, B69), and as "set (not shown)" where it does. **Don't drop an
  enrich base Load takes, keep one it refuses, or print a kept base's user
  information, query or fragment.** (`TestARewriteKeepsTheEnrichmentBases`,
  whose credential rows put a credential in one part of a base alone, so
  that each part is shown or not on its own, and
  `TestARewriteOverTheDefaultsWritesWhatAFirstInstallWrites`, a rewrite
  over the defaults writing the bytes the first init wrote.)
  **So is the update check's switch written off** (2026-11-09, backlog
  B761's PR 1), as the enrichment switches are: `priorUpdate` reads
  `update.checkEnabled` from the file's bytes on its own (`readPriorSwitch`,
  which `priorEnrich` reads its two switches with), so no variable's value
  reaches the file; a false is kept as false and a true written as no key,
  as a first install writes it; one that does not read, or a block that is
  no block, keeps nothing and is named by its line, never its value, and
  `warnUpdateNotKept` says update checks are on now and how to turn them
  off; `printKept` lists the switch kept. **Don't drop an opt-out written
  off: the enrichment switches, or the update check's.**
  (`TestARewriteKeepsTheUpdateCheckSwitchWrittenOff`.)
  **So is 1-bit Cloud's switch, off and on** (2027-01-01, backlog B2059):
  `priorCloudCopy` reads `cloudCopy.enabled` from the file's bytes on its
  own (`readPriorSwitch`), so no variable's value reaches the file. Unlike
  the three opt-outs it is kept as it was written, an on as an on. An off
  that got lost would turn the copying to 1-bit Cloud on without a word,
  since absent is on. An on is what counts where the environment names
  another setting that a control plane decides (`Config.CloudCopyOffered`);
  a file that names one itself is not rewritten at all. A file without the
  switch gets none, and no empty block: a release from before the key does
  not start with one. One that does not read, or a block that is no block,
  keeps nothing and is named by its line, never its value, and
  `warnCloudCopyNotKept` says that without it the console offers the
  copying, and how to turn that off; `printKept` lists the switch kept.
  **Don't drop 1-bit Cloud's switch, off or on, or write one into a file
  without it.** (`TestARewriteKeepsTheCloudCopySwitch`.)
  `TestInitRewriteKeepsTheTLSPairItsConfigNames` and its siblings run the
  real initCmd twice over one `--dir` and assert the exit code, the saved
  config and the fingerprint at the paths `resolveCertPaths` finds.

- **A flag the run would not write is never dropped without a word, and
  a posture flag stops no first install** (2026-09-29, backlog B61).
  `--domain`, `--email` and `--admin-tls-proxy` describe a public install
  and were ignored without `--public`, silently: measured, a loopback first
  install given all three exited 0 and saved none, and a `--yes --force`
  rewrite of a PUBLIC install given `--domain` and `--admin-tls-proxy` but
  not `--public` exited 0 with a loopback config, the endpoint every paired
  device dials dropped. `warnIgnoredPostureFlags` decides, after the
  overwrite decision and before the preflight: **a rewrite of a PUBLIC
  install is refused, exit 2, the config untouched** (the flag says the
  operator meant public, and the rewrite would make that install loopback,
  dropping the endpoint); **a first install, and a rewrite of a loopback
  install, warn and go on** (each writes a working loopback install and
  loses nothing; refusing the loopback rewrite, the first draft, would fail
  a script that rewrites with `--yes --force` on every run, passing these
  flags, on its second run, where its first only warned); **a run that
  keeps the config says nothing more** (every flag goes unused, which
  "keeping it" says, and an idempotent `bridge init --yes` re-run must go
  on working). **Don't refuse a run over one that loses nothing by it**:
  a refusal is for the rewrite that would cost the devices their route.
  `--email` with `--public --admin-tls-proxy` is unused too (the bridge
  then runs no ACME client) and warns. Every line names the flags, never
  their values: a `--domain` can carry a password, which `--public`
  refuses without echoing (B54).

The largest package in the repo — 52 production files, ~19k lines, `main.go`
alone 4,698 — and until 2026-09-06 it had **no section here**. Its invariants
were distributed by subject into the sections above (the `bgWriters` join under
Scanner, `SetPostScanHook` under Job pools, the cadence rearm under Config),
which is defensible for a rule about the scanner and useless for a rule about
the wiring itself. The LOUPE run that swept it found five confirmed defects and
four stale claims; the prior-art check explains why, at 20/12/2/6 `cmd/bridge`
mentions across the four `ops/audit-*.md` files.

- **"Always construct, never stop" removes a gate wherever the enclosing `if`
  WAS the gate.** PR #781 converted `if analysisActive {` / `if upscaleActive {`
  into bare blocks so both pools are always built — which is what makes the
  flags hot — and converted every READER to a live predicate in the same commit.
  The WRITE paths had no predicate to convert, so they silently lost theirs: the
  analysis sweeper ran on the default config (`analysis.enabled` is **false**),
  forking a decode per track and pushing a whole-library `indexed_at` delta to
  every paired device 90 s after every boot, while `/v1/analysis/*` 404'd; and
  `POST /v1/upscale` + `DELETE /v1/upscale/variants` gated on an adapter that is
  now never nil, so any bearer-token holder could enqueue sox jobs on a bridge
  advertising `upscaleEnabled: false`. **When a construction guard becomes
  unconditional, enumerate what that guard was gating — the nil-ness of a
  handle is a gate, and it stops being one.** **Every pass stopped short of
  the console's batch** (2026-09-28): #852 restored the two /v1 handlers above,
  #878 (the 2026-09-09 LOUPE) restored `POST /v1/upscale/batch`, and
  `POST /api/upscale/batch` still checked only `BatchCoordinator == nil`, a
  coordinator runServe builds on every bridge. Measured on main with the real
  `serve` and upscale off (the default): 202, `enqueuedCount: 2`, two
  renditions written, while `/v1/health` said `upscaleEnabled: false`; any
  loopback process or public-mode session could do it. The submit now reads
  `admin.Deps.UpscaleActive` first, which runServe wires to `upscaleActiveFn`,
  the closure `WithUpscale` hands /v1 (`TestConsoleBatchGateIsTheV1UpscaleGate`
  requires the same identifier; a nil gate reads as off), and the optimize kind
  reads `OptimizeActive` too, as the projection endpoint does: /v1 refused that
  kind with the CarPlay switch off and the console accepted it. Both read it
  through `Server.optimizeActive` since 2026-09-28, the predicate the player's
  variant summary serves, so "Generate CarPlay" is disabled where this refuses
  (the Admin console section). Both come before
  the scope, and `TestEveryBatchSubmitReadsTheUpscaleGateFirst` sweeps every
  `BatchCoordinator.Submit*` caller by AST. **The console's delete stays open on
  purpose**, as do cancel, list and the failure retry: the owner's call, so an
  operator who switched upscaling off can still reclaim the disk, where
  `DELETE /v1/upscale/variants` refuses. None of them starts sox work.
  **The READS refuse on the store alone, and that is the contract** (backlog
  B108, 2026-09-29): `/v1/download?variant=`, `/v1/waveform`, `/v1/spectrum`
  and `GET /v1/upscale/batches` answer with their feature off as with it on
  (the list on a demo bridge too), and the manifest's analysis fields have no
  gate; only its `variants` are stripped. A switch stops new work, drops the
  work queued for it (backlog B155, the next bullet), and withdraws nothing
  made: a client drops a rendition or a curve it gets a 404
  for, and a delta sync never carries the stripped `variants` (the switch
  bumps no `indexed_at`), so a phone that listed a rendition keeps asking for
  it. PROTOCOL.md said 404 (and 503 for the list) until then, and the owner
  changed the spec to match the code. **Don't gate these reads on the live predicate**:
  `internal/api/feature_off_reads_test.go` pins each route over stubs and
  `TestServeWithItsFeaturesOffServesWhatItMadeBefore` the wiring, through a
  real serve.

- **…and a switch-off also stops the work QUEUED for it: each pool asks its
  live gate when a worker TAKES a job, and drops a job the gate refuses**
  (2026-10-15, backlog B155, the owner's decision). The gates refused only
  new work, and serve never stops a pool, so a queue ran to its end after a
  switch-off, up to 5,000 jobs a lane, while B113's console hid it. Measured
  with the real serve on the dev Mac, one worker, 40 FLACs: after
  `PATCH {"analysisEnabled": false}` answered `live`, 34 more analyses
  landed in 120 s (five-minute files), each a `track_analysis` write and an
  `indexed_at` delta to every paired device; after `upscaleEnabled: false`,
  37 more renders (one-minute files, about 300 MB of sidecars) in under a
  minute, and the batch read `completed 40/40`. With the fix, one more of
  each: the job already running. The analysis pool takes
  `analyze.WithLiveGate(analysisActiveFn)`, the gate /v1 reads; the
  transcode pool `SetLiveGate(kindGates.admits)`, on the one
  `renditionGates` runServe builds (the closures POST /v1/upscale reads per
  kind, which the stale-rendition heal reads too). The gate is asked once
  per job, after the stop check and before anything runs or shows on the
  worker grid. A refused job is `outcomeDropped`: not run, its dedup claim
  given back in finishJob's one critical section, counted as neither done
  nor failed (`PoolStats.Dropped`, which no wire or console DTO carries),
  and, in the transcode pool, announced (`SetOnJobDropped` →
  `Coordinator.OnJobDropped`), because a batch waits on every job it
  enqueued and sat `running` forever without the event. A batch with
  dropped files ends `cancelled` (`batchState.settle`, from the three job
  callbacks and both queue-full truncations, and the same error from the
  post-loop drain check), counting only work that ran, its `error`
  naming how many files were not rendered and that a resubmit renders them
  (measured: 36 of 36, the 4 that ran counted covered). The sweepers offer
  their dropped tracks again at their next pass with the feature on
  (measured: 36 of 36 analysed after an Analyze-now nudge). Switching a
  feature on nudges no sweep, so without one that pass is the sweep's tick
  (`scanIntervalSec`, six hours by default) or the next scan's nudge.
  **A job already RUNNING when its gate closes
  finishes**, by decision: one job per worker, 3.5-3.8 s for an analysis
  and 5.5-5.7 s for a 192/24 sox render of a five-minute FLAC on the dev
  Mac (a DSD render runs minutes), and cancelling one needs a per-job
  cancel and a new outcome on every error exit. A run of drops logs ONE
  line with its count, kept by the one `dropburst.Tracker` both pools use
  (`internal/dropburst`, guarded by the pool's own mutex): a run ends once
  no accepted job is left undecided (the queue's length cannot stand in,
  because a worker holding a job it has not decided would then log a second
  line) or when a job runs, and the drop that ends it writes the line
  before its count: `Tracker.Drop` takes a critical section of its own
  ahead of finishJob's, the order every exit keeps. **Don't fold Drop into
  finishJob's section** (a review suggestion on #1247, declined): one
  section writes the line after its unlock, so the count is visible before
  the line, and a test reading the log once the pool was idle failed 6 of
  20 runs that way. **The transcode gate is
  the rendition FAMILY's, never the enqueuer's** (`renditionGates.admits`:
  the kind's gate, an empty kind being the batch's upscale, AND the
  DSD-render gate for a DSD source): the pool dedups on (source, variant),
  so a phone's request for a rendition a sweep or a batch queued rides that
  job, and a gate only one enqueuer passed would drop the phone's request
  with it. Residual, for that reason: switching pre-generation alone
  (`autoOptimize.enabled`) off stops the next sweep, not the up to
  `maxPerSweep` jobs the last one queued, which are the CarPlay family's.
  **Don't drop a job at Enqueue, release a dropped job outside finishJob's
  critical section, count a drop as done or failed, ask the gate before the
  stop check (a job the stop took is shutdown's), key the transcode gate on
  `Background` or `BatchID`, or end a burst on the queue's length.**
  `TestAQueuedAnalysisDoesNotRunOnceTheGateCloses`,
  `TestAQueuedRenderDoesNotRunOnceItsGateCloses` and
  `TestABatchWhoseQueuedFilesAreDroppedEndsCancelled` lead the pools' and
  the batch's tests (`pool_live_gate_test.go`, `batch_live_gate_test.go`),
  `TestAJobStillBeingDecidedKeepsItsBurstOpen` pins the burst's end,
  `TestAQueuedRenderRunsOnlyWhileItsFamilysGateIsOpen` the family table and
  `TestThePoolsTakeJobsUnderTheV1Gates` the wiring; thirteen controls each
  reddened exactly the tests predicted (ops/engineering-log.md). The two
  pools' tests share their scenarios through `internal/pooltest`, a
  test-only package each pool adapts its own pool to, keeping its own tests.

- **…and a value runServe DECIDES from the config while it builds Deps is a
  boot snapshot, however live its reader is** (2026-09-28).
  `admin.Deps.ProjectedSize` and `AvailableDiskSpace` were function literals
  called in place that answered nil unless `upscale.enabled` was true at
  that moment, and the projection handler read nil as "feature off".
  Measured with the real `serve`, flipping `upscaleEnabled` through
  `PATCH /api/settings`, which answered `live` both times: `GET
  /api/library/browse-projection` answered 503 `upscale-disabled` after the
  switch went on and 200 after it went off, while `/v1/health` followed it,
  and with no sox on PATH it projected while health said off. The same nil
  made `GET /api/upscale/variants-dir` report `freeBytes: 0`, "0 B free" on
  the Library roots page, on every bridge booted with upscaling off. The two
  sat directly above `OptimizeEligible`, whose own comment records this fix
  for `optimizeEnabled`. Both helpers are now wired on every bridge, and the
  handler refuses on `s.upscaleActive()`
  (`Deps.UpscaleActive`, the batch's gate and /v1's, which
  `TestConsoleBatchGateIsTheV1UpscaleGate` pins) before the target read, the
  walk and the disk probe. **A function literal called where a Deps field or
  a `With*` option is written decides on a WIRING fact (a nil handle), never
  on the config**: `TestNoDependencyIsDecidedFromTheConfigAtConstruction`
  sweeps runServe for one that reads `cfg`, `cfgHolder`, `liveCfg()` or a
  live predicate outside the closure it returns. **A `live` row in
  `ops/settings-apply-semantics.md` is a claim about every consumer, and
  `TestMatrixDocMatchesWhatTheHandlerReports` checks only the REPORT**: it
  passed throughout. The consumers are checked by a boot test that flips the
  field through the PATCH and asks each one
  (`TestServeProjectionFollowsTheLiveUpscaleGate`, which answers serve's sox
  probe itself, `serveOpts.soxProbe`, so the switch-on leg means something
  on a host without sox, and checks health agrees before it compares; it
  put a stand-in sox first on PATH, POSIX only, until B105, under Build,
  CI, and test discipline).

- **…and a LIVE reader of the flag alone splits the gate too: every consumer
  that answers "is upscaling on" reads `upscaleActiveFn`, the flag AND a
  usable sox** (2026-09-28). Four read `upscale.enabled` live and without the
  sox half: the console's tile (`Deps.UpscaleStats` / `UpscaleBusy`, and the
  Settings chip that takes its verdict from it), `/v1/upscale/stats`'
  `enabled` (whose PROTOCOL.md row says "matching `/v1/health.upscaleEnabled`"),
  the auto-optimize sweeper and its Jobs card, and `Deps.OptimizeActive`. On
  a bridge without sox, health said off and they said on, and the sweeper
  WORKED on it: its decodability check reads a failed probe as "can decode",
  so it queued every eligible track, each job failed with a WARN and struck
  its file, and the third strike suppresses a file from pre-generation for 30
  days. Measured with the real binary, six hi-res tracks, a 20 s cadence: 18
  jobs, 18 WARNs, all six suppressed within 40 s; restarted WITH sox, every
  sweep still queued nothing (`remaining: 0`, rendered "all caught up") until
  `POST /api/upscale/failures/retry`. A toolchain fault recorded as a fact
  about the files. **The CarPlay kind reads one closure**,
  `carPlayOptimizeActiveFn` (the upscale gate AND the optimize switch):
  `WithCarPlayOptimize`, `Deps.OptimizeActive`
  (`TestConsoleCarPlayGateIsTheV1CarPlayGate`, the only pin possible, since
  both of its readers ask `UpscaleActive` first) and, with the pre-generation
  flag, the sweeper. **A card that reports a switch beside a gate says why
  they differ**: the auto-optimize card's `enabled` is the switches, `active`
  the gate, and `degradedReason: "sox_missing"` the difference, rendered as a
  "degraded" badge, a hint of its own that clears when the probe (30 s TTL)
  finds sox, and "not run" where a refused sweep's `disabled` would read
  "turned off". No restart is needed and none is advised. The settings PATCH
  gives `optimizeEnabled` and `autoOptimizeEnabled` the sox reason
  `upscaleEnabled` had. `TestServeWithoutSoxReportsUpscalingOffOnEverySurface`
  boots the real serve on a PATH with no sox and asks every surface; it and
  the report test were red on the old code, and seven controls each turn red
  only the assertions of the surface they revert. The transcode pool struck
  a file for ANY runner error, a missing sox included, which left a job
  queued inside the probe's TTL after sox disappears; this said "Still open"
  until the next change the same day made a tool the host lacks strike
  nothing and v48 expire the suppressions it had written (the TRANSCODE
  bullet under **Job pools**).

- **…and a surface that reports the gate beside its tool reads both from
  ONE probe: a cache over the shared one is a second clock** (2026-09-28,
  backlog B45). The console's two stats endpoints kept a 30 s cache of the
  sox precheck on top of `soxToolchainCache`, and the /v1 pair's two
  adapters each kept one over a `transcode.PrecheckSox` of their own, so
  `enabled` (the gate, on the shared probe) and `soxAvailable` (another
  cache) answered probes up to 30 s apart. Measured with the real binary,
  the two caches put 20 s out of phase and sox then taken off the PATH:
  `enabled: false` beside `soxAvailable: true` for 14 s on both console
  endpoints; after the fix they moved on the same poll. All three read
  `soxCache.precheck` per snapshot now (the console's `soxAvailability`, the
  adapters' `soxPrecheck`). The per-poll fork CodeRabbit flagged on #110 is
  the shared cache's to cap: a warm read is a mutex and a clock read, and
  the SSE tick already read that cache through the gate.
  `TestServeReadsSoxThroughTheSharedProbe` refuses a sox probe anywhere in
  cmd/bridge outside the shared probe and the CLI's once-per-run preflights
  (`soxProbeCallers`), and requires every precheck wiring to be
  `soxCache.precheck`. **Don't give a surface a cache of its own to save a
  probe: give the shared one to it.** Serve's boot line about a feature
  without sox said "— disabling", which reads as a demotion a restart
  undoes; it says "stays off until sox is installed (no restart needed)".

- **Every subcommand tail resolves its config through `loadCLIConfig`.** The
  `--config` flag defaults to the EMPTY string, so `config.Load(*configPath)`
  resolves nothing and the command dies with `read config ""` on any host where
  the operator did not pass `--config` — while the flag's own help promises the
  `./bridge.yaml`-then-platform fallback only `loadCLIConfig` implements. Two
  shared tails missed the migration and took six commands with them, including
  `bridge token revoke`, the documented orphaned-token recovery path.
  `TestNoSubcommandTailBypassesLoadCLIConfig` now sweeps the package against a
  four-entry allowlist of sites holding an already-resolved concrete path.

- **A GC or reaper whose "in use" set comes back EMPTY must refuse, not
  proceed.** `runArtworkGC` treated an empty referenced set as "everything is an
  orphan" and would unlink the whole cache — permanently for the scanner-written
  `local-<sha256>-500.jpg` covers, which the mtime skip gate stops it from
  regenerating. Its own docblock records this shipping once via a wrong DB path;
  that fix corrected the path and left the shape. Reachable today by a `--config`
  naming another install, or a run between a root flip's `WipeFilesystemTracks`
  and the rescan. An empty set with an EMPTY cache is still a clean exit — check
  the directory, not just the set.

- **`LiveHost` must accept the routing key's spelling.** `upnp_track_routing.server_udn`
  holds `StableServerKey` (lowercased); the SSDP cache is keyed on the raw
  advertised UDN and nothing folds it. An upstream whose UDN carries any
  uppercase character walked, routed and reached the phone — then 503'd
  `upnp_server_offline` on EVERY byte fetch, across `/v1/download`,
  `/dlna/file/{trackID}` and the web player. Exact `Get` first, folded scan as
  fallback; the cache holds single digits of entries, and the fallback measures
  **411 ns / 912 B at five upstreams**, which is noise against proxying a FLAC.
  **Don't memoise it in package-level state** — `runServe` is re-entered
  in-process by the launcher menu, so the memo outlives the cache it describes.

- **An operator-facing promise is a contract with an expiry date.** The uninstall
  prompt told operators the bridge "has no code path that can delete `--library`
  files (read-only by design)" — true when written, false since delete-as-trash
  landed. Scope such a promise to the COMMAND, not the product. Guard it by
  driving the real function (`actUninstall` with a buffer), never by scanning the
  source: this package's commentary names what it discusses, so a text scan
  reports its own docblock.

- **One `bridge serve` per data dir, decided before its first write: runServe
  takes an exclusive kernel lock on `<dataDir>/server.lock`
  (`lockServeDataDir`, over `fsutil.TryLock`) right after the read-only config
  checks and the data dir's preparation, ahead of the TLS mint, the token
  store, `server.pid`, the migrations, the updater's boot marker and every
  sweeper** (2026-10-02, backlog B208). A second serve of a live data dir ran all its wiring and
  failed only at the bind. Measured with two runServes on one data dir: its
  batch coordinator's `RecoverInterruptedBatches` marked the live bridge's
  running batch `interrupted` for good, its exit removed the live bridge's
  `server.pid` (so `bridge doctor` then FAILed the live bridge's own ports)
  and rewrote `tokens.json`, and a second serve on ports of its own (`--addr`,
  another config naming the data dir) never failed at all: two bridges served
  one database. Now it exits 1 at once, naming the data dir and the pid
  `server.pid` records, having written nothing in the data dir. **The lock
  needs the data dir, which comes from the config**, so the one write that
  can come before it is `--init-if-missing`'s seed config, made only where
  no config file exists, which is never the config a live bridge loaded;
  building the seed in memory to lock first would copy `Load`'s env and
  path resolution (declined on #1140). **Only a lock another serve
  HOLDS refuses**: any other failure (a filesystem that keeps no locks answers
  ENOLCK or EOPNOTSUPP; a lock file this user cannot open) prints one line and
  serves without the check, since a lock that cannot be taken must not stop a
  bridge from starting. Since B606 (2026-11-02, the next bullet) that is a lock
  that cannot be taken on a data dir that is there: a data dir serve cannot
  prepare refuses before the lock is tried, the lock makes nothing, and the
  line says which kind of answer the lock met (B537 item 1). **A kernel lock, not a lock FILE**: the kernel drops it
  with the process however it exits, a SIGKILL included (measured on macOS,
  Linux and Windows), so the stale-lockfile objection the next bullet records
  is not about it. The file stays: never unlink a held lock file, or a later
  serve locks a new file at the same path beside the old holder. **flock and
  LockFileEx, never fcntl**: the lock belongs to the OPEN FILE, so a second
  runServe in the same process (the launcher menu, every serve test) is
  refused as well, where fcntl's per-process record locks would let it
  through. **Released by runServe's own defer, after every teardown registered
  below it** (the writer joins, the store close, the pid file's removal), and
  never left to the `*os.File`'s finalizer, which closes a file nothing
  references, and so releases its lock, at whatever collection finds it while
  the serve still serves (`TestServeFreesTheDataDirWhenItReturns` runs with
  automatic collection off for that reason). On Windows the release unlocks
  before it closes (a close's release may lag), and the locked range refuses
  other handles' reads, so nothing reads `server.lock`. **The lock file opens
  through the data dir's `os.Root`**: `Precreate`'s O_EXCL refuses a link at
  that path and a plain open then follows it, so a serve run as root would
  create or lock whatever file a planted link names, as root; through the
  root a link out of the data dir is an error (warned, not a refusal).
  **Not the listeners
  first**: binding before the wiring would refuse nothing on ports of its own.
  And **`server.pid` is removed only while it names this process**
  (`removeServerPIDFile`), for a serve that ran without the lock. Tests:
  `TestASecondServeOfALiveDataDirChangesNothing` (both shapes, red on main on
  every check), `TestServeStartsWhereTheDataDirCannotBeLocked`,
  `TestServeFreesTheDataDirWhenItReturns`,
  `TestRemoveServerPIDFileKeepsAnotherProcesssRecord`,
  `TestServeLockFileKeepsTheInstallOwnerAsRoot` (as root, on dido: a lock
  file `sudo bridge serve` left root's would lock the service user out of
  the check), `TestServeLockFileThatLinksOutOfTheDataDirIsNotFollowed`, and
  fsutil's `TestTryLockRefusesASecondOpenOfTheFile` and
  `TestALockDiesWithTheProcessThatHeldIt`.

- **…and before that lock serve refuses a data dir it cannot prepare: `prepareServeDataDir` makes it (`fsutil.MkdirAll`, whose walk as root gives what it makes its parent's owner) and then requires a directory there by `os.Stat`, and its `*dataDirUnusableError` names the data dir and the entry in its way (a regular file, a link to one, a link to nothing, at the data dir or above it), exit 1 before the player's state, the TLS mint, the token store, `server.pid` and the migrations; a link that leads to a directory, and a data dir not made yet below one, are taken; and `lockServeDataDir`, which makes nothing, still serves where no lock can be taken on a data dir that is there, saying the kind: a `*dataDirUnlockedError` marked `noLocks` where `fsutil.KeepsNoLocks` reads TryLock's answer, said without claiming the filesystem keeps no locks, which ENOLCK does not show, and every other failure, the lock file's open included, as before** (2026-11-02, backlog B606, the owner's decision of 2026-10-31; B537 item 1). **Don't fold the preparation back into the lock, refuse a data dir that is there over a lock that cannot be taken (a lock file this user cannot open, a read-only filesystem, a directory at `server.lock`), over a link that leads to a directory, or over what cannot be written there (the player's preflight and the doctor say that), or word the no-locks line as proof that the filesystem keeps none.**

  *The defect.* `runServe` went on after every `lockServeDataDir` error that
  was not contention, and the lock made the data dir first, so MkdirAll's
  errors were among them: the EEXIST of a data dir where a link to nothing
  stands, at the data dir or above it, and the ENOTDIR of one that is, or is
  below, a regular file. Serve then started without its lock, skipped
  `AdoptPlayerState` and `CheckPlayerStart`, started no player, and went on
  to its first writes. Measured on the branch's seams (127d1b90, which change
  no behaviour), with the config keeping the TLS pair outside the data dir,
  for each of five shapes (a regular file, a link to nothing and a link to a
  regular file at the data dir; an ancestor that is a regular file or a link
  to nothing): serve printed "could not lock …", minted the TLS pair, and
  exited 1 only at the token store ("open token store: stat token store: …
  not a directory", the file shapes) or at the manifest store ("open manifest
  store: mkdir store dir: … file exists", the link shapes, after the pid
  file's warning). The commands that take the lock beside a serve did no
  better over a data dir that is a regular file: restore and reset-player
  said the lock could not be taken and to fix its permissions or use storage
  that supports locking; clear-missing kept the admin probe, passed its
  prompt and failed at the store; the DAC bind exited 0 having written the
  binding into bridge.yaml.

  *The decision* (the owner, 2026-10-31): refuse. Serve refuses to start,
  with an error naming the path, when it cannot prepare its data dir; a lock
  that cannot be taken on a directory that is there goes on as before, since
  serve must never fail to start over a lock.

  *The preparation.* `prepareServeDataDir` makes the data dir with
  `fsutil.MkdirAll` (as root each directory it makes takes the owner of the
  directory it is made in, `mkdirAllAsRoot`), then asks `os.Stat` again and
  requires a directory: MkdirAll answers nil for a directory there, and one
  replaced since is refused all the same (`prepareServeDataDirWith` takes a
  test's MkdirAll). Its `*dataDirUnusableError` names the data dir and,
  from what `os.Lstat` and `os.Stat` find at the entry MkdirAll's
  `*fs.PathError` names (`whyNotMade`, `notADirectory`), the entry in the
  way: "X is a regular file, not a directory", "X leads to T, a regular
  file, not a directory", "X is a symbolic link to nothing", MkdirAll's error
  beside it; any other failure (a parent this user cannot write) is "it could
  not be made: …". `errors.Is` reaches MkdirAll's error (`fs.ErrExist`,
  `syscall.ENOTDIR`), and the kinds are `fsutil.EntryKind`'s. Where an
  ENOTDIR's entry cannot say so, an MkdirAll naming the entry its own make
  failed at, below the one in the way, which no Lstat reaches, the refusal
  walks up the data dir's path past every entry Lstat cannot reach to the
  first entry that is there, and names it when it is no directory
  (`blockingEntry`, round 2, Argon): a directory there is no blocker and
  names nothing. Since B659 (2026-11-02) both are fsutil's,
  `fsutil.NotADirectory` and `fsutil.BlockingEntry`, the one walk bridge
  doctor's data-dir and player-storage lines read too (the B659 entry, after
  the B603 one), and whether an entry os.Lstat calls no directory leads to
  one is asked of os.Stat, as os.MkdirAll asks it (a Windows junction to a
  directory). Go 1.27's `os.MkdirAll` names the entry in the way itself,
  an ancestor that is a link to a regular file included (measured on
  legion0: for `A/sub` and `A/sub/data` with `A` a link to a regular file it
  answers "mkdir A: not a directory"), so the walk guards another MkdirAll,
  and `TestThePreparationNamesTheEntryInTheWayBelowWhichMkdirAllFailed`
  pins it through the seam. runServe asks it right after the read-only
  checks, before it initialises any of its runtime state (the one write
  above it is `--init-if-missing`'s seed config, `writeAutoInitConfig`,
  which can make the config's directories and write bridge.yaml, and only
  where no config is there), and exits 1, saying "serve: the data directory
  D cannot be used: WHY; bridge serve starts only on a data directory it can
  make or use: move what stands in its way, or set dataDir in bridge.yaml to
  a directory". A link that leads to a directory is taken,
  the data dir's own entry or an ancestor's (Linux and NAS installs keep one
  there, and refusing it would break their upgrades), and so is a data dir
  not made yet below such a link, which MkdirAll makes through it; as root
  over a data dir that is there, a directory or a link to one, MkdirAll's
  walk returns at its first stat and neither makes nor chowns anything
  (`TestPreparingAnExistingDataDirectoryAsRootMakesAndGivesNothing`, which
  covers the preparation alone, on a directory that can be statted: the lock
  and serve's later writes on a read-only filesystem are not claimed). What
  can be written there is not asked: a lock file that cannot be opened in a
  directory that is there is the lock's fallback, and the player's preflight
  (`backup.AdoptPlayerState`, `backup.CheckPlayerStart`) and bridge doctor
  say whether the data dir can be written. The four commands that take the
  lock beside a serve prepare it first too (the restore bullet below).

  *The order* (round 2, Codex). The player's state preflight
  (`playerStatePreflight`: AdoptPlayerState, then CheckPlayerStart, under
  the data dir's lock alone) runs on every boot, the player on or off, after
  the preparation and the lock. The refusal test ran with the player off,
  where nothing showed the preflight's order, so it would have passed with
  the preflight moved ahead of the preparation. It now runs a stand-in in
  the preflight's place (`serveOpts.playerStatePreflight`) that counts its
  calls and requires none, and
  `TestServeRunsThePlayersStatePreflightOnceItsDataDirIsPreparedAndLocked`
  requires its one call to find the data dir made and its lock held. With
  the preparation moved after the preflight (round 2's negative control),
  both go red.

  *The lock's answers* (B537 item 1). `lockServeDataDir` makes nothing now:
  a data dir that is not there is a lock file that cannot be opened. It
  answers a `*serveDataDirHeldError` for contention (`fsutil.ErrLocked`:
  EWOULDBLOCK and EAGAIN on unix, ERROR_LOCK_VIOLATION on Windows), and a
  `*dataDirUnlockedError` for anything else, marked `noLocks` where
  `fsutil.KeepsNoLocks` reads TryLock's answer (ENOLCK, EOPNOTSUPP, ENOTSUP,
  `errors.ErrUnsupported`, which ENOSYS matches; Windows' ERROR_NOT_SUPPORTED
  and ERROR_INVALID_FUNCTION) and never for the lock file's open. Serve
  serves on after either and says which: "serve: no lock was granted on L
  (ERR): another process may still hold one, and serve continues without
  exclusive use of the data dir" (round 2's shorter line, Codex; round 1's
  named the NFS mount and the kernel out of lock records), worded so
  because ENOLCK is no proof that the filesystem keeps none (Linux answers
  it when it cannot allocate a lock record, on a filesystem that keeps locks
  and while another open holds one: the config lock's `noLockToGive` asks
  again for that reason); and
  "serve: could not lock L (ERR); serving without the check that no other
  bridge serve runs on this data dir" for a permission, I/O or descriptor
  error and an open that failed, as before. The kinds are told apart in the
  line alone: what serve does after each is what it did. The migration's
  ladder lock sorts its answers the same way (scanner.md's ladder bullet).

  Pinned by `TestServeRefusesADataDirectoryItCannotPrepare`,
  `TestServeRunsThePlayersStatePreflightOnceItsDataDirIsPreparedAndLocked`,
  `TestPreparingTheDataDirectoryRefusesWithItsPathAndItsCause`,
  `TestThePreparationAsksAgainWhatStandsThereOnceItIsMade`,
  `TestThePreparationNamesTheEntryInTheWayBelowWhichMkdirAllFailed`,
  `TestPreparingAnExistingDataDirectoryAsRootMakesAndGivesNothing`,
  `TestServeStartsOnADataDirectoryALinkLeadsTo`,
  `TestServeStartsWhereTheDataDirCannotBeLocked`,
  `TestServeStartsWhereTheLockFileCannotBeOpened`,
  `TestPreparingTheDataDirectoryAsRootGivesEachDirectoryItMakesItsParentsOwner`,
  `TestServeSaysWhichKindOfLockItCouldNotTake`,
  `TestServeSaysNoLockWasGivenWhereTheKernelHadNoneToGive`,
  `TestTheDataDirsLockSortsEachAnswerIntoItsKind` and fsutil's
  `TestKeepsNoLocksReadsOnlyTheNoLocksAnswers`; the record is in
  `ops/engineering-log.md`, 2026-11-02, B606.

- **A lock file is opened through `fsutil.OpenLockFile`, which asks again
  when its create loses a race** (2026-10-14, backlog B185). On macOS 27 an
  openat(2) with O_CREAT that loses a concurrent create of the same name
  answers ENOENT rather than opening the file the winner made: 596 of 900
  opens by three concurrent openers on 27.0.1, with or without O_NOFOLLOW,
  while open(2) on the whole path never did, and every retry opened the
  file. `lockServeDataDir` took that ENOENT for a data dir that cannot be
  locked, so of two serves started at once on a fresh data dir the second
  went on unlocked beside the first; the store's migration lock lost the
  same race. **Don't open a lock file with a bare
  `os.Root.OpenFile(name, O_CREATE)`** (`TestOpenLockFileOpensForEveryConcurrentOpener`,
  `TestServesLockingAFreshDataDirAtOnceTakeItOnce`, both red on macOS 27.0.1
  before the retry).

- **`bridge restore`, `bridge reset-player` and `bridge manifest clear-missing` hold the data-dir lock for the whole run; restore and reset refuse if the lock cannot be taken, and reset repeats both of restore's admin-port checks around its confirmation; each of them, and `bridge output dac bind`, prepares the data dir first as serve does and refuses one it cannot prepare, before it writes anything (`holdDataDirForMutation`, B606), clear-missing and the bind keeping the admin-port probe where only the lock cannot be taken; and restore then takes the store's lifetime lock exclusively (`manifest.HoldStoreExclusive`: it refuses while any command has the library database open, and on storage that grants no lock) and asks the restore's journal, both before it looks at its snapshot (B653 PR 2a), and `backup.RestoreWithOptions` asks that journal under its own hold, before the snapshot's lock, for every caller; where it replaces the database it holds the install marker's lock from its admission, taken before its turn of bridge.yaml's lock, through its record and the database's copy (B653 PR 2a's third round), and mints the restored database's epoch once it has let bridge.yaml's lock go (its fourth round).**
  Restore and clear-missing mutate the store from a second process,
  where `Store.mu` does not reach and `busy_timeout` is a retry rather than
  a serializer. Each takes `lockServeDataDir` (the kernel lock `bridge
  serve` holds, the bullet above) before it reads the store or writes, and
  releases it only after the last write, so a serve started during the
  confirmation prompt, or one whose admin address is ephemeral, is refused:
  the lock does not depend on the admin port. A `*serveDataDirHeldError` is
  the refusal, and the message is the lock's own, which names the pid
  `server.pid` records when it records one. Any other error from the lock
  means it could not be taken (a filesystem that keeps no locks, a
  permissions error, a directory where the lock file goes). Since B470 5a0,
  restore refuses that case too: its reservation merge requires an exclusive
  lock, not a best-effort probe (`TestRestoreRequiresAnExclusiveDataDirLock`).
  `clear-missing` still falls back to the admin-port probe and its message. The lock
  is the guarantee between these commands and a serve. The probe stays as
  a second guard against a serve that continued after a lock error other
  than contention and therefore holds none: when the lock was taken and
  the admin port is fixed, both probes still run and a bridge that answers
  is refused with the probe's message
  (`TestARestoreOverAnUnlockedServeRefusesWithTheProbe`). An ephemeral
  admin port cannot be probed; the lock alone decides there
  (`TestAFreeLockLetsRestoreProceedOnAnEphemeralAdminPort`). A killed
  holder does not block the next restore: the kernel drops the lock with
  the process (`TestAKilledDataDirHolderDoesNotBlockRestore`, and
  `TestALockDiesWithTheProcessThatHeldIt`). This bullet said until
  2026-10-12 that the two commands only probed the admin port, and until
  2026-10-02 that an interprocess lock was declined because a stale lockfile
  after an unclean exit blocks `restore` at exactly the moment an operator
  needs `restore`: true of a lock FILE, and not of this kernel lock.

  Since B606 (2026-11-02) each of them, and `bridge output dac bind`, first
  prepares the data dir as serve does (`holdDataDirForMutation` runs
  `prepareServeDataDir` before the lock) and refuses one it cannot prepare,
  before its prompt and before anything is written, naming the data dir and
  what stands in its way ("restore: the data directory D cannot be used: D is
  a regular file, not a directory (…)", then "Move what stands in its way, or
  set dataDir in bridge.yaml to a directory, then re-run this command.").
  Over a data dir that is a regular file, restore and reset-player had said
  the lock could not be taken and to fix its permissions or use storage that
  supports locking, clear-missing had kept the admin probe, passed its prompt
  and failed at the store, and the bind had exited 0 having written the
  binding into bridge.yaml. A data dir not made yet is still made, so a
  restore onto a fresh box restores. Their policies for a lock that cannot
  be taken on a data dir that is there are unchanged: restore and
  reset-player refuse, clear-missing and the bind keep the admin probe
  (`TestEveryCommandThatMutatesTheDataDirRefusesOneItCannotPrepare`,
  `TestEveryCommandThatMutatesTheDataDirKeepsItsLockPolicy`).

- **A snapshot captures the console account and the harvest state, and
  restore brings the account back signed out** (2026-10-13, backlog
  B200). The bundle was `bridge.db`, `tokens.json`, the TLS pair and
  `bridge.yaml`. A public console's `adminauth.json` (username, bcrypt
  hash, `passwordChangedAt`) lived only in the data dir, so a restored
  bridge had no account and the operator set the password again.
  `atlas-harvest.json` is the other file of that shape: the harvest
  token and the result cursor, last submit, booklet check and pending
  covers (`atlasharvest.State`). Harvested rows are already in the
  manifest database. Without the file the restored bridge still serves
  them, and the harvest waits until the app provisions a credential
  again and the cursor starts over. The file is small, secret-grade
  like the token store, and is not re-derived, so the snapshot copies
  it byte for byte. Both files are optional: a missing source is
  skipped (`os.ErrNotExist`), an older snapshot whose `Files` list
  omits one restores exactly as it did, and a loopback install with no
  account is unchanged. Schema stays 1.
  **Sessions are not restored.** `load` keeps every session the file
  still holds and treats a copied `sessionsRevokedAt` as already seen,
  so a byte copy of a signed-in console signs the restored host in.
  Restore rewrites the file once, through `adminauth.SignedOutFile`:
  the account stays, `sessions` is omitted, and the marker moves with
  `nextSignOut` (now, or one nanosecond past the stored marker when the
  clock does not). That is the store's own sign-out. A file with no
  account is copied unchanged. A file that does not parse fails the
  restore before ANY file is written, so a live account is not replaced
  and a missing one is not created. **Sign the account out before the
  loop, never at its turn in it**: the manifest lists it after
  `bridge.db`, the token store, the TLS pair and `bridge.yaml`, and a
  check at its turn left a half-restored install. Login tickets stay
  out of the bundle. Both files are written at `0600` by the same
  `writeFrom` the other copies use (`fsutil.KeepOwner`, one chown).
  **`writeFrom` streams an `io.Reader`: never read a copy's source
  whole** — Restore copies `bridge.db` through it, and a whole read held
  the database in memory. The CLI, the serve ticker and the console
  snapshot all name them through `buildBackupSources` and
  `buildRestoreTargets`.
  (`TestRestoreBringsTheConsoleAccountBackSignedOut`,
  `TestRestoreOfASnapshotWithoutTheConsoleAccountLeavesItAlone`,
  `TestRestoreRoundTripsTheHarvestState`,
  `TestSnapshotSkipsAMissingConsoleAccountAndHarvestState`,
  `TestRestoreRefusesAConsoleAccountThatDoesNotParse`,
  `TestRestoreRefusesAnUnparseableConsoleAccountBeforeWritingAnyFile`,
  `TestSignedOutFileKeepsTheAccountAndDropsSessions`,
  `TestBuildBackupSourcesNamesTheConsoleAccountAndHarvestState`,
  `TestSnapshotAndRestoreAsRootKeepTheConsoleAccountAndHarvestState`,
  `TestCopyFileStreamsRatherThanReadingTheFileWhole`.)

- **A snapshot captures the player's identity, and restore gives the box
  the snapshot's: read by the player's rule before any snapshot data is written,
  and written by the identity file's own writer** (2026-10-22, backlog
  B505). `<dataDir>/player-uuid` is the player's identity to a controller
  (PR 5a makes it the OpenHome device's UDN), and the bundle did not hold
  it, so a restored box kept the identity it had, or had none and made a
  new one: every controller saw a new player. `Sources.PlayerUUID` and
  `Targets.PlayerUUID` name it, through `buildBackupSources` and
  `buildRestoreTargets`. `Snapshot` copies it as stored, 0600, whatever it
  holds (a backup that refused a damaged identity would stop every
  backup), and skips a box with none. **The snapshot's identity wins over
  the box's**: a restore makes the box the bridge the snapshot was taken
  from, its database, tokens, TLS pair and config included, and that
  bridge's player is the device its controllers know by that UUID. A
  snapshot without the file, taken before B505 or of a box whose player
  had none, leaves the box's identity as it is and makes none. `Restore`
  reads the copy before its loop, by the player's own rule
  (`config.ReadPlayerUUIDFile`: a file, opened without waiting, so a
  named pipe, a directory or a device in its place fails the restore at
  once, before any snapshot data is written, B525; one lowercase UUID, white space
  after it and nothing else, 128 bytes at most), for the console account's
  reason: the manifest lists the file last, and a check at its turn would
  come after every other file was replaced. A copy that does not hold one
  UUID fails the restore before any snapshot data is written; the refusal names
  the copy and says to remove it from the snapshot, which restores the
  rest and leaves the box's identity as it is (a copy the snapshot lists
  and no longer holds is skipped). The refusal tests restore the database
  too and watch its -wal and -shm, and the CLI's a track added after the
  snapshot: a check moved after the database step, the first file a
  restore writes, passed tests that restored no database (round 2,
  Codex). The UUID is written by `config.WritePlayerUUIDFile`, the writer
  `EnsurePlayerUUID` uses: the UUID and a newline, 0600 whatever the
  copy's mode, one `KeepOwner`. B470 5a0 writes schema 2: older restores refuse it,
  while the new restore also reads schema 1. Before this UUID and every
  other identity file, restore durably merges and raises both reservation
  marks; the reservation is never copied by the file loop. A valid captured UUID must match the live reservation's UUID;
  a mismatched pair refuses, with ordinary reset retaining the floor before
  the next mint. The UUID-only upgrade takes the jumped adoption (B524);
  reservations refused as data get the player reset command advice;
  cancellation and file-access errors refuse backup without it,
  and a captured UUID without a floor refuses with discard advice while
  the live UUID remains, or retry advice if it vanished during capture.
  A lone local discard seal is completed before restore preflight; that
  local marker write imports no snapshot data.
  An identity replacement also durably removes the destination queue before
  writing the UUID; restoring the same UUID keeps its queue. The floor survives identity replacement, so a non-file live UUID may be replaced without reading it. No snapshot UUID leaves the live reservation
  alone too. The full arithmetic, assumptions, exhaustion remedies, crash
  order and release coupling are in History-rules-player.md under the
  restored-identity rule. Two boxes running one identity at once are
  unsupported; use the newest snapshot when moving to another box. **Don't restore
  `player-uuid` as bytes, and don't let a copy that does not hold one UUID
  reach the loop.**
  (`TestBackupAndRestoreGiveThePlayerTheIdentityItHad`,
  `TestARestoreRefusesAPlayerUUIDThatIsNotOneUUIDAndSaysWhatToDo`,
  `TestSnapshotCarriesThePlayerUUIDAndRestoreWritesItAsTheIdentityFile`,
  `TestSnapshotSkipsAPlayerUUIDTheBoxDoesNotHave`,
  `TestRestoreOfASnapshotWithoutThePlayerUUIDLeavesTheIdentityAlone`,
  `TestRestoreRefusesAPlayerUUIDThatIsNotOneUUIDBeforeWritingAnyFile`,
  `TestRestoreRefusesANamedPipeForThePlayerUUIDAtOnce`,
  `TestRestoreOverANamedPipeAtTheBoxsPlayerUUIDDoesNotWait`,
  `TestSnapshotAndRestoreAsRootKeepThePlayerUUID`,
  `TestBuildBackupSourcesNamesThePlayerUUID`.)

- **`probeBridge` cannot answer for an ephemeral admin port, and must say so.**
  It fails closed on anything but connection-refused, which is right; but
  `adminAddress: …:0` names no port to dial, so the default produced "a bridge
  is answering on 127.0.0.1:0" about an address where nothing can. Refuse with
  the true reason. **PARSE the port** — a text compare against `"0"` accepts
  `"00"`, and `validatePort` runs `Atoi`, so every spelling of zero is legal.

- **The positional-scope class covers `--path`, not just `--filter`.** It was
  closed twice without being swept: #856 fixed `enrichment retry`, #882 fixed the
  four `--filter` commands, and `bridge duplicates` / `bridge enrichment misses`
  still parsed with `--path` empty — where an empty path scope emits a query with
  no `WHERE` clause at all, so a full-table answer comes back presented as the
  scoped one. Read-only, which is exactly why it survived both passes. Grep for
  the PATTERN (a flag whose empty value means everything), not the symptom.

- **A `stopFn` that signals is not a join.** `internal/integrity`'s watchers
  closed a channel and returned, while `runServe` defers that stop ahead of
  `Store.Close()` — an ordering that means nothing unless the stop waits. Both
  loops now join, grace-bounded. **And the work has to be cancellable for the
  wait to mean anything**: the adapters passed `context.Background()`, so the
  wait would have delayed `Store.Close()` behind work that was never going to
  stop.

- **A cancel has to reach the process that WRITES, and `exec.CommandContext`
  reaches only its direct child.** The standalone macOS Tailscale app's CLI
  helper at `/usr/local/bin/tailscale` is a shell script that runs the app
  WITHOUT `exec`, so the kill landed on `/bin/sh` and the app, an orphan now,
  wrote `<dataDir>/tls` after `runServe` had returned. On a Mac running
  tailscaled, `TestServeWiresResolvedConfigPathIntoAdminAndBackups` failed 6
  of 116 runs in one afternoon (`TempDir RemoveAll cleanup: unlinkat
  …/data/tls: directory not empty`). CI has no tailscaled and never saw it.
  Every CLI call in `internal/tailscale` runs in its own process group now,
  and `stopTreeOnCancel` kills the group. **Neither the group kill nor the
  join is enough alone.** On macOS a child forked while the signal is
  delivered can miss it (45 of 4,830 cancels in a probe), and it holds the
  output pipes, so `Wait` returns only once it has exited (8 of 8 escapes),
  and the auto-pilot joined on `bgWriters` with it. **Never set `Cmd.WaitDelay` there**: it unblocks
  `Wait` by closing those pipes, which abandons exactly the process the join
  exists to outlast. `TestServeLeavesNoTailscaleCLIRunning` drives a
  wrapper-shaped fake through the real exec path and pins the kill;
  `TestServeWaitsForAnInFlightTailscaleMint` holds a mint that ignores its
  context and pins the join. Neither sees the other's defect. (#997) The
  first, like `TestCancelStopsTheWholeCLIProcessTree`, asks whether the CLI
  has EXITED (`proctest.Exited`), not whether kill(pid, 0) still finds it,
  which a zombie is (#1024, under Build, CI, and test discipline).

- **A Tailscale check with no usable answer is made again after 30 seconds,
  then after 1, 2, 4 and 8 minutes and every 15 until an answer comes; a
  complete answer, whatever its mint says, and a host without Tailscale wait
  for the daily check, but after a mint that a leaving client cut off the
  next check comes within 30 seconds (`tailscaleAutoPilot.record`,
  `mintSoon`)**
  (2026-12-28, backlog B1808). A music server that was up before its Tailscale after a reboot
  missed the one check of its day. The pass took the `*.ts.net` name and
  certificate away, which is right for that moment, and nothing asked again
  for up to 24 hours, with the good pair on disk all along. A miss is a call
  that failed, or one that found the program and no name, as while the daemon
  starts. A tailnet with MagicDNS off answers the same and is asked every 15
  minutes too: one local process each time. A refused mint is not asked for
  sooner, since mints have a quota. A Tailscale that comes back may try one.
  One goroutine makes every scheduled check (`runRenewer`, on
  `runSweepLoop`), so a call that hangs would be its last: the check has 30
  seconds and the mint 10 minutes. A call that ran out of time failed, so
  `passCancelled` is asked with the pass's context. The check's own has always
  ended by then, and every failure would read as a cancelled pass.
  A click on "Re-mint cert" and a scheduled check may overlap, and no lock is
  held across a call, since one that hangs would block the button. `record`
  is called where the answer is known, so the last answer decides and not the
  last pass to end: a click that misses while a scheduled mint runs is not
  hidden by that mint's success. A miss takes the name away and publishes its
  snapshot before it is recorded. A complete answer sets the name and the pair
  from disk once more in one step with the wait, and publishes after. So a
  day's wait never begins beside what an older miss left. Only the loop's own
  misses lengthen the wait. A click changes it, and wakes the loop, where it
  turns a miss into an answer or an answer into a miss.
  A click's mint runs on its request's context, so a tab that closes ends it.
  The answer is settled by then, and with no pair on disk the bridge would be
  without a certificate for a day. `mintSoon` puts the first short wait back,
  unless a newer miss has set one, and the loop's check mints if no fresh pair
  is there. No browser can cancel that one. A second click whose mint is
  refused meanwhile can cost one request more.
  A row of misses logs its first line, then only a line whose text differs and
  every miss of the button, and one line once the name is back. An answer
  without a name logs nothing.
  **Don't record the answer at the end of the pass, take a refused mint for a
  miss, let a click lengthen the wait, ask `passCancelled` with the check's
  own context, leave either call without its limit, or hold `a.mu` across
  one.** `TestTheBridgeAsksTailscaleAgainAfterAMissedStart`,
  `TestAMissedDailyTailscaleCheckIsAskedAgain`,
  `TestARemintClickAndTheTailscaleScheduleShareTheOutcome`,
  `TestAMissBesideACompleteAnswerLeavesTheName`,
  `TestTailscaleIsAskedLessOftenTheLongerItIsDown`,
  `TestASettledTailscaleAnswerWaitsForTheDailyCheck`,
  `TestATailscaleCallThatHangsEndsWithItsLimit`,
  `TestMissedTailscaleChecksKeepTheLogShort` and
  `TestAStoppedTailscaleCheckAsksNothingMore` pin it.

- **A Tailscale certificate counts only while it is valid for the name
  Tailscale gives now (`servesName`): the one in memory, the one on disk and
  the one a mint leaves are each asked, one that isn't is neither served nor
  reported, and the same check asks for a new one; a new name is published
  at once, with no certificate, and a check that got an older one changes
  nothing more, however its mint ends (`tailscaleAutoPilot.latestName`)**
  (2026-12-29, backlog B1984). The pair's files keep their names through a
  rename, which leaves no orphans, and nothing asked whose certificate they
  hold. After a machine or a tailnet was renamed in Tailscale the bridge gave
  out the new name and served the old one's certificate under it, which every
  client refuses. With more than 14 days left it skipped the mint as well, so
  neither a restart nor "Re-mint cert" helped, for up to eleven weeks.
  `servesName` asks what a client asks, `VerifyHostname`, so a wildcard and
  another letter case are fine, and whether the certificate has ended. It
  goes by the clock and not by the start of the pass, which a mint can leave
  ten minutes behind. A pair that had ended and could not be renewed was
  still reported, so the bridge gave out a name that `Manager.Get` answers
  with its own certificate. The first day is left out: a small computer
  without a clock starts in the past.
  Memory is asked first, before the suffix is set. A renamed machine keeps
  its tailnet and so its suffix, and the old certificate would go on
  answering for the new name through every early return and a mint that is
  refused. An unfit pair on disk is as good as none, and stays there until
  the mint overwrites it; handed to `settled`, it would be back in memory. A
  valid one near its end serves through a refused mint, as before. A minted
  pair for another name is an error, like one that can't be read.
  A mint takes up to ten minutes, and a rename can fall into it.
  `latestName` is the name in the latest complete answer, and a miss leaves
  it alone. A new one is published in the step that finds it: the snapshot
  before it would give out the dead name for as long as the mint takes, or
  for longer after one that was cut off. The first name of all replaces none
  and waits for the end of the pass, so a cancelled first pass still
  publishes nothing. Before each change a pass asks whether its name is still
  the latest, in one step with the change under `a.mu`. One that has been
  overtaken changes nothing and answers with the latest snapshot. A new name
  also clears `lastMintAttempt`: otherwise a click soon after the old name's
  mint would clear the certificate and then be held back, with the next check
  a day away.
  Accepted: a late mint may leave the old name's pair on disk. The new one
  serves from memory, and the next start or daily check asks for another.
  **Don't install or report a pair, or hand one to `settled`, without asking
  it, refuse one for a first day that has not come, set the suffix before an
  unfit one has left memory, let a check with an older name install, publish,
  print or shorten the wait, or hold a new name to the old one's 30 seconds
  between mints.** `TestAStartAfterARenameGetsACertificateForTheNewName`,
  `TestARenameWhileTheBridgeRunsGetsACertificateForTheNewName`,
  `TestARenameLeavesNoCertificateForTheOldName`,
  `TestACertificateThatHasEndedIsNotReported`,
  `TestAMintedCertificateForAnotherNameIsNotServed`,
  `TestACertificateValidForTheNameStays`,
  `TestALateMintForTheOldNameChangesNothing`,
  `TestAClickAfterARenameIsNotHeldBackByTheLastMint` and
  `TestDisableDuringAMintLeavesNothingOfIt` pin it.

- **A cancelled pass is not a failed one, and a join makes the difference
  visible.** `detectAndMint`'s context is cancelled by shutdown, by
  `Disable()` and by an admin client leaving mid-"Re-mint now" (RefreshNow
  runs on the request's context). `passCancelled` returns the latest snapshot
  and logs and publishes nothing (a new name was published before its mint
  began, B1984), because the Detect error branch
  UNLOADS the LE cert and the MagicDNS suffix: a cancel read as a failure left
  every `*.ts.net` client on the self-signed cert until the next good pass,
  up to a day later. A DEADLINE is still a failure. **Only an ERROR the
  cancel caused is quiet**: a call that COMPLETED reports a fact (exec
  answers success only when the process finished on its own), and the pass
  applies it. Re-checking the context after a success was proposed in
  review and declined, because it would discard a completed "Re-mint now";
  `TestACompletedTailscaleCallIsAppliedAfterACancel` pins it. Joining a
  writer makes its cancelled exit path run before shutdown completes, so
  check what that path reports and what it changes. (#997)

- **…and the backup ticker applies the rule by asking the ERROR too,
  because one error can carry both** (#998). A shutdown during the startup
  snapshot (a `VACUUM INTO`, long on a big library) printed `backup
  (startup): snapshot failed: vacuum manifest db: context canceled`, and one
  during the prune printed two more lines about a pass that failed at
  nothing. `ctxerr.WithoutCancellation(ctx, err)` (`internal/ctxerr`, so
  every loop can ask it; it was `withoutCancellation` in `cmd/bridge` until
  the follow-up below) returns err with ctx's cancellation taken out, and
  the ticker reports what is left. Both of its
  conditions are load-bearing: ctx is CANCELLED (a deadline is a failure),
  and the error IS that cancellation (a snapshot's file copies do not watch
  ctx, so an I/O error that lands during a cancelled pass is a failure). An
  `errors.Join` is filtered child by child: `PruneContext` and its orphan
  sweep keep going past a directory they cannot remove or read, then join
  those failures with `ctx.Err()` when a later cancel stops them, so
  `errors.Is` on the whole error would silence the failures with the cancel.
  A join under a `%w` WRAPPER is reported whole, cancellation text
  included, since the wrapper cannot be rebuilt around what is left without
  losing its context (Gemini's suggestion returned the filtered inner error
  and compared errors with `==`, a runtime panic on an uncomparable type).
  A stopped snapshot leaves nothing to report: `Snapshot` removes its
  partial directory, destination file included
  (`TestSnapshotStoppedMidVacuumLeavesNothing` cancels INSIDE the running
  VACUUM), so the backups directory is as the pass found it. The run state
  keeps `sweepFinished(nil)`, the recorder's "no new counts" for a failed
  pass and a stopped one alike, because `running` must clear. **This did
  not close the class**: a survey the same day found about 33 more log sites
  that report a shutdown cancel as a failure (scanner batch writes,
  enricher, updater poll, harvest `tick_error`, fingerprint and smart-mix
  sweeps, integrity watchers, UPnP ingest, tsnet). Each subsystem it named
  has had its change since: the fingerprint and smart-mix sweeps (#999),
  the scanner's writes (#1000), the enricher (#1001), the updater (#1002),
  the harvest tick (#1003), the integrity watchers (#1004), tsnet's start
  and status query, UPnP ingest and the premium-cover record (#1005), and
  the tsnet goroutine's binds and HTTP/3 serves (#1009, the bullet after
  next). The rule #999–#1005 follow is the next bullet. A site is
  covered only once its own change has landed, so check the code
  before assuming one outside those is. (Until #1009 this still named
  only #999's two, through the six changes that followed it.)

- **Every loop `runServe` starts reports a shutdown as a STOP, and a log
  site in one asks `ctxerr.WithoutCancellation` with the context its PASS
  runs on** (#999, #1000–#1005). The scanner, enricher, updater, harvest
  client, integrity watchers, fingerprint and smart-mix sweeps, tsnet and
  UPnP ingest all do. The PASS's context, because a timeout derived from it
  is a failure: a harvest request that runs out of its own time while the
  loop is live is reported (`TestATickWhoseRequestTimesOutStillReportsIt`),
  and for the updater's "Check now" the pass IS the request. Sites that
  check only `ctx.Err() == nil` (the scanner's lookups, the enricher's
  searches) are the older, looser form and were left: each is a read the
  next pass redoes. That looser form is RIGHT only where the error cannot
  carry the cancellation: a tsnet node the shutdown closed under
  `ListenTLS` fails with the node's own error, so `tsnetListen` asks the
  context alone. Where the stop leaves its OWN mark on the error, ask the
  error and not the context: both discovery clients' M-SEARCH sends drop
  `net.ErrClosed`, which only each client's `Stop`'s close produces
  (`discovery.SendFailureLog`, the advertiser's NOTIFY burst likewise), and
  still report a genuine failure that lands during the stop (2026-09-28,
  under DLNA, UPnP and discovery). **A stopped pass reports no failure the stop caused, and
  records no verdict, count or status for the work the stop
  interrupted.** A `ctxerr` site still reports any other failure, even
  one that lands during the shutdown (#998's second condition). The
  enricher's fetches absorb their own errors, so a cancelled portrait
  search used to reach `markSkipped`, which counted `no_mb_match` and
  logged `enrichment skipped` for a verdict it never wrote. It now stops
  at `stampEnriched` / `markSkipped`, where every path converges, never at
  the five absorb sites (a sixth would be the one that forgets), and the
  row stays `enriched_at = 0`. The updater's `LastError` and the console's
  UPnP "Rescan now" keep the last result that ANSWERED, and a premium
  cover whose version record a shutdown stopped stays PENDING, so the next
  pass records it. What a pass DID before the stop is still summarised,
  marked `cancelled` (the integrity sweeps; an orphan walk that did not
  finish is `tick cut short`, never `tick complete`). A shutdown during
  `runServe`'s STARTUP is a stop too: the first-run upscale seed, the one
  start-up database step on the serve context, exits 0 when the shutdown
  lands in it, whether its error is the cancellation or the
  `sql.ErrTxDone` its commit answers once database/sql's own goroutine has
  rolled the transaction back (B662, the next bullet;
  `disarmEarlyRollback`, B613's, is the other start-up step on that
  context that can exit 1, and says its stop itself; this said "the one
  startup step that runs on the serve context and exits 1" until then).
  **The scanner's final flush DROPS its batch on
  a cancel, deliberately**: the skip gate compares each file with its
  STORED row, which the dropped write never touched, so the next scan
  redoes exactly what was dropped. Three traps. A cancellation error from
  an AUTOCOMMIT statement does not prove the write did not land (modernc
  answers `ctx.Err()` whenever its interrupt fired, a committed statement
  included). database/sql can answer `sql: statement is closed` in place
  of the cancellation (1 in 3,000 measured), which is reported rather than
  matched by its text, and so can `sql.ErrTxDone`, which a loop reports
  too, as `ctxerr.WithoutCancellation` does, and a start-up step takes
  for its stop beside a cancelled stop context (B662). And a context
  cancelled BEFORE the call can pass a
  test without reaching the site at all: the seed's `GetUpscaleTarget`
  failed on it first and the seed was skipped, so the test was green on
  the unfixed code. Cancel INSIDE the call the test names
  (`internal/sqlitetest`'s collation over the column a write moves, or a
  fake upstream that cancels and holds), assert that the cancel happened
  there (`mustHaveReachedGitHub`), and give every stopped test a twin
  failing on a LIVE context: without one, the site's "never log" control
  cannot bite, which happened twice here. Joining the tsnet start
  goroutine was #997's class, not this rule's; #1009 did it (the bullet
  after next).

- **A stop that lands in a start-up step on serve's context exits 0 only
  on that stop's own artifacts: serve's stop context cancelled and an
  error made of the cancellation and `sql.ErrTxDone` alone, the error a
  commit answers once database/sql's own goroutine has rolled the
  transaction back (`stoppedBeforeServing`)** (2026-11-06, backlog B662).
  macOS run 41480956932 failed `TestServeRunsThePlayersWatcherWhileThePlayerIsOn`
  with `serve exit code 1; stderr=seed upscale target: sql: transaction
  has already been committed or rolled back`: the test stops serve once
  its hotplug watcher has read once, and the watcher starts before the
  seed, so the stop can land while serve seeds the upscale target on its
  fresh database. #1005 had taken the seed's `context canceled` for a stop
  (the bullet above) and nothing else. The seed is
  `SetUpscaleTarget(ctx, …)`: `BeginTx`, two upserts and `Commit`, all on
  serve's own context. `BeginTx` gives the transaction a child of it and
  starts `Tx.awaitDone`, which rolls the transaction back as soon as that
  child is done, marking it done before anything else. A statement on the
  cancelled context answers `ctx.Err()` (database/sql's `grabConn` asks the
  context first, and modernc answers `ctx.Err()` for a statement its
  interrupt goroutine saw cancelled, one that completed included), which
  is #1005's case. A cancel that lands after the last statement's driver
  call has returned, with the rollback's mark before the seed reaches
  `tx.Commit()`, leaves `Commit` to find its context done and the
  transaction done, and it answers `sql.ErrTxDone` without calling the
  driver's Commit (go1.27.3's `sql.go`, `Commit`). A statement whose
  `grabConn` passed its context check just before the cancel and found the
  transaction done just after the rollback's mark answers it too. Neither
  carries the cancellation, so the seed exited 1. Not a transaction used
  twice, and not a statement on another context: every call of the seed
  takes serve's own `ctx`, unshadowed from runServe's first line to the
  seed. **Clean shutdown is a serve-level outcome**: `stoppedBeforeServing`
  (serve_startup_stop.go) is the seed's one check, the cancellation's case
  and the ended transaction's together, so the two cannot drift. It asks
  `errors.Is(stopCtx.Err(), context.Canceled)`, never any `ctx.Err()`, so a
  deadline stays a failure as `ctxerr.WithoutCancellation` rules, and
  `stopArtifactsOnly`, which walks the error as `errors.Is` does: the
  cancellation as `ctxerr.WithoutCancellation` reads it, or `sql.ErrTxDone`,
  wrapped or joined, and nothing else beside them, so a disk's refusal that
  arrives after the stop still fails, and so does a wrapper of nothing.
  **The store still returns the error**: the console's batch submit calls
  `SetUpscaleTarget` too and takes nil for a committed update. **And
  `ctxerr.WithoutCancellation` is unchanged**: it keeps reporting a
  deadline and an unrelated failure during a shutdown, and the
  `sql.ErrTxDone` a loop's commit meets after a stop stays the measured
  residual its doc names (one reported line). The transaction code is
  unchanged; its test seam (`Store.SetUpscaleTargetBeforeCommitForTest`,
  `serveOpts.upscaleTargetBeforeCommit`) is nil in production. The audit
  of every start-up database call and transaction `runServe` reaches is
  in `ops/engineering-log.md` (2026-11-06, B662): the seed is the one on
  serve's context; the store's open, its migrations, the scanner's
  `last_full_scan` read and the batch coordinator's recovery run on
  `context.Background()`, where a stop cannot reach them, and
  `GetUpscaleTarget`'s stop only skips the seed. The tests hold the seed
  between its last statement and its commit, stop serve, wait at the
  driver for database/sql's rollback (`sqlitetest.WatchRollbacks`, the
  bullet on the store-level hold under **Build, CI, and test
  discipline**), and only then let it commit:
  `TestAServeStoppedAtItsUpscaleSeedsCommitExitsCleanly` (red without the
  fix, exit 1 with exactly the CI's stderr), its twins that stay failures
  (`TestAServeWhoseUpscaleSeedFindsItsTransactionEndedStillFails`, the
  same `sql.ErrTxDone` with the stop context live;
  `TestAServePastItsDeadlineAtItsUpscaleSeedsCommitStillFails`;
  `TestAServeWhoseUpscaleSeedFailsAsItIsStoppedStillFails`, an unrelated
  error after the stop) and `TestAStopEndsAStartUpStepOnlyByItsOwnArtifacts`,
  the predicate's table. **Don't take `sql.ErrTxDone` for a stop on a
  live context or past a deadline, take any `ctx.Err()` for the stop, let
  an error beside the stop's artifacts pass, make the store swallow the
  error, or teach `ctxerr.WithoutCancellation` the rule.**

- **A goroutine serve starts is stopped by a context the TEARDOWN
  cancels, and joined before anything it uses is closed** (#1009).
  runServe ran the embedded tsnet node's start (up to five minutes,
  interactive auth included), its HTTP/3 binds and its HTTPS listen on
  one goroutine it never joined, on serve's context, and its deferred
  teardown closed the node, which upstream forbids "before or
  concurrently with Start". **serve's context is not the teardown's**:
  runServe's own cancel is its FIRST defer, so it runs LAST, and on an
  error exit (the admin console cannot bind, say) the whole teardown runs
  with serve's context live. A start waiting for auth went on waiting,
  and a listen that landed after the close was published and served on a
  node that was gone (CodeRabbit on #1005). `tsnetFront`
  (tsnet_bringup.go) runs the goroutine on a context of its own, and its
  `stop` (the shutdown branch's since #1019, deferred for every other
  exit) cancels it, refuses publication and takes what was
  published in ONE critical section, drains that, waits for the goroutine
  and every HTTP/3 Serve it started (drains and wait share one grace;
  running out costs a line), and only then closes the node. **A server is
  served only once it is published**: starting each HTTP/3 server as it
  bound let a shutdown mid-bind close the node under one nothing could
  see, which then reported `h3 serve tsnet` with quic's `transport
  closed`. The wrapper's half: a `Close` that lands during `Start` marks
  the server closed and cancels that start WITHOUT waiting (upstream's
  own start takes no context), and the start closes the node it built
  instead of publishing it; after Close, or on a context already done,
  Start builds nothing. **A drain is a wait too, and stop's is bounded**:
  quic-go runs `ServeHTTP` inside the wait `http3.Server.Shutdown` makes
  past its deadline (it calls `Close`, which waits for every connection's
  handling), so an HTTP/3 handler that ignores its context (a read from a
  hung mount) held an unbounded drain, and the exit, for as long as it
  blocked (CodeRabbit on #1009). `stop` is therefore the ONLY drainer of
  the tailnet side: the shutdown branch's early drain of the tailnet
  HTTP/3 servers was the same wait, ahead of stop's. The LAN HTTP/3 drains
  had the same shape (next bullet). **Hold the window, not its
  aftermath**: a first draft of the listener test released the listen
  after runServe had returned, and PASSED on the unfixed code, because
  runServe's final cancel had run by then and #1005's post-check caught
  it. The window is between the node's close and that cancel, and the
  test holds serve there on its `tsnet close:` print. The publication
  gate has no seam a boot test can hold, so it is driven directly.
  **The one goroutine the stop leaves behind** (2026-11-06, backlog
  B660): the install's confirmation (`serveProbation`,
  serve_probation.go) runs on `scanCtx` and is joined through
  `bgWriters`, but each of its readiness rounds runs on a goroutine of
  its own, because one of its answers is `GET /v1/health` asked in
  process through the API handler, and `ServeHTTP` takes no cancel (the
  health handler's endpoint walk is a singleflight that ignores its
  caller's context). A round still out at its bound is a no, no second
  round starts beside it, and the stop does not wait for it: a handler
  that never returns would otherwise hold serve's exit, this bullet's
  defect. What such a round reads after the teardown fails as a read of
  a closed store does, and its answer is dropped.
  `TestAHealthCallThatNeverReturnsIsNotReadyAndDoesNotHoldTheStop` holds
  the call until after serve has exited 0.

- **An HTTP/3 drain is bounded, drained ONCE, and its socket closed a
  moment AFTER the grace, never at it** (#1010). Both LAN HTTP/3 drains,
  the shutdown branch's (beside HTTPS) and the defer every other exit
  takes, waited for `http3.Server.Shutdown` with no bound, so a LAN
  HTTP/3 handler that ignored its context held serve's exit for as long
  as it blocked: the previous bullet's defect, on the LAN. `lanHTTP3`
  (lan_http3.go) owns the server, its socket and its one drain: `stop`
  waits out the grace and `http3ForceCloseAllowance` (1 s) past it,
  prints a line if the drain is still running, and closes the socket
  under it. **Once, because a second drain is a second wait**: the
  `Close` that `Shutdown` calls past its deadline holds the server's
  mutex while it waits for the handlers, so the defer's second
  `Shutdown`, after a bounded branch, blocked on that mutex for as long
  as the first. The comment it replaced called the two calls idempotent,
  which held only for a drain that finished. **The allowance, because
  `Close` writes each connection's CONNECTION_CLOSE BEFORE it waits for
  the handlers**: a socket closed the moment the grace ran out lost the
  client's close 20 of 20 times on macOS and on Linux, whether the
  connection was idle, streaming or held, and the client learned of it
  only from its idle timeout (quic-go's default is 30 s). The writes land
  within 4 ms of the deadline. #1009's `stop` closed the tailnet node at
  exactly that moment, so it takes the same allowance (`drainedWithin`).
  **Bound a wait by what the thing you close is still doing, not by the
  deadline alone.** `stop` closes the socket itself, not the drain's
  goroutine when it returns: a held handler would keep the port bound,
  and the launcher menu's next start would fall back to HTTP/2.
  `Shutdown`'s error is printed only once it has returned, so nothing
  reaches stderr after runServe has.   The boot tests hold a LAN request
  through `serveOpts.wrapAPIHandler`, and hand serve a TCP listener and
  a UDP socket on one port (`holdLoopbackTCPAndUDP`), because serve
  prints no UDP address.

- **An event stream ends when shutdown starts, and an ordinary request
  keeps the grace** (2026-10-08, backlog B216). `http.Server.Shutdown`
  closes idle connections and does not cancel a handler.
  `GET /v1/events` and `GET /v1/pairing/{id}/events` select on the
  request context and on the serve context the stop cancels before it
  drains (`Server.EndEventStreamsWhen`). Since sync phase 2 every
  foreground phone holds one of the first, so every stop ran the whole
  5 s grace and logged `http shutdown: context deadline exceeded`.
  HTTP/3 did the same: quic-go's `Shutdown` stops new streams and does
  not cancel one already running, and the drain logged
  `lan h3 shutdown: context deadline exceeded`. Measured on a real
  `serve` with both protocols held: before, the HTTP/3 handler returned
  at 5002 ms while the client was still reading at 8 s, the HTTP/2
  streams were still open at 8 s, and both deadline lines printed.
  After the streams selected on the serve context, each ended with a nil
  read error in the same millisecond the stop ran, and neither deadline
  line printed. The first wiring also parented every API request on
  that context, and with that parent `serve` returned 11 ms later. That
  parent cancelled a manifest page, a favorites write and an artwork
  read the moment the stop began. The streams select on the context
  themselves, set once before the listeners accept. Ordinary requests
  keep the context net/http gives them and finish inside the grace
  (`TestAnOrdinaryRequestInFlightAtShutdownCompletes`: 200, and the
  request context is still live). With the parent gone, `serve` returns
  in about a second, inside the grace: the HTTP/2 GOAWAY wait on a
  connection the parent used to abort. The handler returns the 200 it already
  flushed. The phone reads that as a finished stream and reconnects. A
  404 is the demo fallback and is not this path. **A download is left
  alone**: `ServeContent` does not read the request context, so an
  in-flight file still occupies the grace, which is what the grace is
  for. The console already parented its own server
  (`admin.Server.Serve`'s `BaseContext`), which is what ends
  `GET /api/events`, and that parent was left as it was. `Connection:
  keep-alive` is sent only when `ProtoMajor < 2`
  (`setEventStreamHeaders`): HTTP/3 forbids that field name, and a
  client that enforces it dropped the stream before a shutdown could be
  measured. Removing the serve-context select turns
  `TestEventStreamsEndWhenServeShutsDown` red again (both deadline
  lines, streams still open at 8 s). Putting `BaseContext` or
  `ConnContext` back on a production API server turns
  `TestAnOrdinaryRequestInFlightAtShutdownCompletes` red, because the
  request context is cancelled, and
  `TestAPIServersLeaveOrdinaryRequestsTheirOwnContext` red with it.

- **On a shutdown the LAN and the tailnet drain TOGETHER, under one
  grace** (#1019). The shutdown branch drained the LAN servers and
  returned, and only then did the deferred `tsnetFront.stop` begin on
  the tailnet's. With an HTTP/3 request held on each side, SIGINT to
  exit measured 12.0 s. With a client on each side keeping its
  connection open past GOAWAY it measured 10.0 s, and the tailnet served
  a new request one second after SIGINT. **`docker stop` sends SIGKILL
  after 10 s**, and tsnet is how the image joins a tailnet, so both cases
  were killed mid-drain, before the node's close, the writer join and
  `Store.Close`. The branch now starts `stop` beside the LAN drains on
  the SAME context: 6.0 s and 5.0 s. **A teardown called from two places
  stops once.** The defer stays for the error exits, so `stop` runs under
  a `sync.Once`, as `lanHTTP3.stop` does. Without it the deferred call
  drained again, on the mutex of an HTTP/3 server still in Close (a
  second grace and a second line), and closed the node a second time.
  `stop` takes the drain's context, and the defer builds one when it
  RUNS, never when it is registered. quic-go's own client closes an idle
  connection on GOAWAY, so the 10 s case needs a client that does not.
  `TestServeShutdownDrainsTheTailnetBesideTheLAN` pins the ORDER, not a
  duration: it holds the LAN drain's give-up line and requires the
  tailnet's HTTPS listener to be closed already, which the old order
  cannot do on any host. The error exits still drain one after another.

- **A snapshot a shutdown cancels STOPS, and `VACUUM INTO` went on past its
  cancel in three places** (2026-09-29, backlog B63). modernc stops a
  running statement with `sqlite3_interrupt`, which SQLite reads only
  between the steps of a statement that is running. On CI's Windows leg a
  serve test's startup snapshot still held `data/backups/<stamp>/bridge.db`
  after `runServe` returned: the `bgWriters` join had given up on it, as
  it must (grace-bounded), and the TempDir cleanup met the open file.
  **The commit reads no interrupt**, and VACUUM INTO builds its output in
  a page cache the size of its source connection's (2 MB by default), so
  what is still cached at the end is written by the commit: a database
  under 2 MB was copied whole there. Of 3,818 cancels that landed while
  the statement ran (an 820 KB database, dev Mac), 2,053 finished the
  copy anyway, and on nomos under disk contention the commit spent 2.3 s
  writing a 316 KB copy after its cancel, which the driver then answered
  as `context.Canceled` and the snapshot threw away. `cache_size(-64)` on
  the snapshot's source connection (`snapshotSourceQuery`) makes the copy
  write as it goes and leaves the commit 64 KB (220 of 3,722; a 118 MB
  snapshot took 326 to 698 ms whatever the cache). **A busy handler
  sleeps through it**: `busy_timeout(5000)` answered a cancel 300 ms into
  a lock wait 5 s later, with `database is locked`. The source takes
  `busy_timeout(100)` and `retryWhileBusy` waits out a longer lock between
  attempts, on the context, for `snapshotBusyPatience` (5 s) in all:
  0.11 s now. **A cancel before the statement starts is cleared by it**
  (`sqlite3Step` resets the flag when no other statement is active, and
  the driver checks the context before it arms the interrupt): 2 of
  4,000 random cancels, each a whole copy. The INTO target is a Go SQL
  function (`vacuumTarget`), which SQLite evaluates once the statement
  runs and before `OP_Vacuum` copies anything, and which refuses a
  cancelled snapshot. What is left of the statement is a cancel in the
  commit's last 64 KB, which keeps the output file open until the
  statement returns (the next bullet). **Don't raise the source's cache,
  don't give the snapshot SQLite's busy wait back, and don't Ping before
  the VACUUM** (a Ping is a statement that waits on the lock too, and the
  first attempt is the probe). Any statement that must stop on a cancel
  meets the same three.
  `TestASnapshotCancelledAsItsVacuumStartsCopiesNothing`,
  `TestASnapshotWaitingOnALockedSourceStopsForItsCancel` (beside its
  control, `TestASnapshotStillWaitsOutABriefLock`) and
  `TestASnapshotWritesItsCopyWhileItCopies` were each red on the old code,
  and each turns red alone when its fix is taken out.

- **Shutdown waits for the backup ticker to close its snapshot file, past
  the shared writer grace** (2026-10-09, backlog B309). The ticker is
  joined on `bgWriters`, and that join gives up after `shutdownGrace`
  (5 s). A startup snapshot is `VACUUM INTO` on the serve context. A
  cancel in the commit's last 64 KB finishes the copy, and the connection
  holds `data/backups/<stamp>/bridge.db` until the statement returns and
  `Close` runs. B216 shortened the HTTP drain from a full grace (an event
  stream held `Shutdown`) to about a second, so the overlap in which that
  commit could finish before serve returned shrank with it. On the Windows
  leg of #1166 (run 37847678515) `TestServeBakesHealthEndpointsIntoThePairingQR`
  and `TestServeProjectionFollowsTheLiveUpscaleGate` then failed TempDir
  cleanup: `unlinkat …\data\backups\2026-10-08T21-43-21Z\bridge.db: The
  process cannot access the file because it is being used by another
  process`. The same evening that leg passed twice on main. macOS deletes
  an open file, so the TempDir cleanup there says nothing.
  `backupShutdownWait` (45 s) is a defer registered after the shared grace
  wait, so on the way out it runs first. **It cancels `scanCtx` itself
  before it waits** (backlog B311): on a stop the parent cancel has already
  cancelled the ticker, but on an early error return (the admin port in
  use) nothing has, and `defer scanCancel()` runs only after this defer.
  Without that cancel every early exit sat out the whole 45 s (bridge
  #1166's CI, run 37865927261, a port collision in
  `TestServeRedeemsThePairingLinksCode`). **Don't drop it.** The wait
  returns when the goroutine does, which is after `db.Close`. A wait that expires logs `shutdown: backup snapshot
  did not close its files within …` and teardown continues; the other
  writers keep the 5 s grace. `vacuumInto` also closes its connection
  before it removes a partial destination: the deferred `Close` used to
  run after `os.Remove`, and on Windows that remove fails while the handle
  is open. `TestAShutdownWaitsForTheStartupSnapshotToCloseItsFile` parks
  the startup VACUUM (`backuptest.WriteSource` before serve,
  `sqlitetest.ArmUntil`), requires this process still has the snapshot
  `bridge.db` open (device and inode of each `/dev/fd` name on macOS,
  `/proc/self/fd` on Linux, an exclusive open on Windows; names only,
  because `os.ReadDir` of `/dev/fd` fails the call with `fstatat`'s
  EBADF when a descriptor closes between the listing and its stat),
  cancels, and requires serve still running
  25 s later — past the drain, the shared grace and the store close's 5 s
  busy wait. With the wait removed, the same test exited 0 in 5.16 s
  while that file was open and logged `background writers did not drain
  within grace`.

- **Anything reading Go source in a test must normalize CRLF first.** No
  `.gitattributes` pins `eol`, so a Windows checkout has CRLF and every
  `\n`-literal scan finds nothing. One such guard failed loudly on the Windows
  leg; its sibling would have passed VACUOUSLY, which is worse. This rule was
  already written under **Build, CI, and test discipline** and was still tripped
  by a session that had read it — the platform leg is what closes that gap.

- **Serve runs the sample-format header pass at once and after every
  successful scan, on a `postScanNudges` channel and `scanCtx`, joined through
  `bgWriters`** (2026-10-23, backlog B513). `runSampleFormatBackfill` calls
  `manifestStore.BackfillSampleFormats` with `apiSrv.Resolver().ResolveChecked`
  (hot on a root change), once at once and once per nudge, until `scanCtx`
  ends. On a first start the pass at once is the one that runs to its end and
  completes the backfill, which is when `/v1/health` advertises
  `sampleFormat` (round 3; scanner.md). `logSampleFormatPass` writes one
  Info line of counts when a pass completed the backfill (once per library)
  or read a header, nothing when it read none (every pass once the backfill
  is done), and a Warn through `ctxerr.WithoutCancellation` for a failure
  that is not the shutdown; `serveOpts.sampleFormatPassed` lets a boot test
  wait on a pass. **Don't give it a `SetPostScanHook` of its own** (the hook
  REPLACES, and the sweepers would lose theirs), **don't drop the pass at
  once** (a startup scan that ends before runServe registers the hook sends
  no nudge, and the rows, and the health key with them, would wait for the
  next scan, six hours by default), **and don't log a path** (counts only;
  the privacy page's rule). (`TestServeGivesARowIndexedBeforeSampleFormatItsKind`
  boots the real serve over a store rewound to before the column and waits
  for a pass that gained a kind and completed the backfill,
  `TestTheSampleFormatPassRunsAtBootAndAfterEveryScan`,
  `TestServeHandsTheSampleFormatPassThePostScanNudge`.)

- **`bridge init`'s preflight grades the install that is THERE, and
  `ensureDoctorClean` prints warns.** init is re-run far more often than it is
  run (service reinstall, config rewrite, data dir moved to a new host) and it
  built `doctor.Deps` from its prompts alone — so the cert checks graded
  `<cfgDir>/data/server.{crt,key}` rather than `cfg.TLSCertPath`, and
  `tls-cert-sans` skipped itself, a nil `CertSANs` being a silent ok. Both are
  wired from a config readable at the TARGET path (`withExistingInstallDeps`,
  #963's name for it, which this bullet gave as `withExistingInstallCertDeps`
  until 2026-09-27); a first install keeps the skip, because a
  narrower want-set than `bridge serve` builds would be a comparison presented
  as authoritative that nobody made. Grading the PRE-init state is the point,
  not a compromise: the cert on disk is the pair a rewrite keeps, and a
  loopback rewrite of a loopback install keeps `customEndpoints`, so there
  the old want-set IS the new one. **This bullet said every rewrite kept
  them until 2026-09-27, and none did** (the bullet on what a rewrite keeps):
  a `--public` rewrite writes the domain's and a posture change starts over,
  so for those two the pre-init grade is about the list being replaced, and
  `bridge doctor` after the run grades the saved one. **The warn printing
  is what makes any of it reach an operator** — every verdict these two checks
  give about that state is warn-level by design (neither is a reason to refuse
  to initialise), and `ensureDoctorClean` printed only on a FAIL, so a check
  wired into the preflight would compute a finding and discard it. Warn-lines
  only, in `printReport`'s layout, nothing at all on a clean host.

- **`bridge doctor` finds its config through `resolveConfigPath` (explicit,
  then `./bridge.yaml`, then the platform dir) and loads only a path it
  FOUND.** A missing config is not an error there, because doctor runs before
  `bridge init`, which is why it is not `loadCLIConfig`. Until #985 it tried
  the explicit path or the platform path and nothing between, so in the image
  (WORKDIR `/data`, config `/data/bridge.yaml`) a plain `docker exec … bridge
  doctor` graded an install with NO config. With no data dir there was no
  `server.pid`, and both port checks FAILed against the bridge's own
  listeners. With no env overrides, `audio-toolchain` read "not enabled"
  beside `BRIDGE_UPSCALE_ENABLED=true`. **`config-dir` grades the absolute
  directory of the config it RESOLVED**: init, `config.Save` and a relative
  `dataDir` all write beside the config the bridge reads, and the check
  CREATES what it is handed, so grading the platform dir beside a
  `./bridge.yaml` vouches for (and leaves behind) a directory nothing uses.
  With nothing found it is the platform dir, where init writes, and it is
  EMPTY when that cannot be resolved, never the working directory. **The
  launcher's doctor row passes the platform path explicitly**: it is offered
  only before that install exists, beside the Setup wizard that writes it.
  **Images up to v0.2.0 still need `--config /data/bridge.yaml`**, which is
  why the docs keep passing it. On those images the Dockerfile and
  docs/docker.md blamed the FAIL on "`bridge serve` writes no PID file" for
  seven weeks after #639 made it write one, and a re-check without the flag
  would have CONFIRMED that, since it failed identically for another reason:
  **measure an old image's doctor with `--config`, or you are measuring its
  config lookup.** **The `config-file` line names the config the report
  graded, and one that is THERE but will not load FAILS.** Until #985 the
  load error was dropped without a word, so a typo'd key read "all clear",
  exit 0, where `bridge status` exits 2 on the same file. The local-first
  lookup made that worse: a broken `./bridge.yaml` shadows a good platform
  config (CodeRabbit's finding). The FAIL is what makes the runbook's
  "validate a config edit BEFORE restarting" step true. **A `--config` that
  names a file that is NOT THERE fails too** ("does not exist"), because an
  operator who names a file asserts it exists; that is loadCLIConfig's rule
  for every other subcommand. `config-dir` then reports "not checked" rather
  than `MkdirAll` the named file's directory, which it always did, so a
  typo'd path created that directory and called it ok. With no flag, a
  missing config is ok and the line names where doctor looked. **`resolveConfigPath` folds EVERY stat
  error into "not found"**, which is right for its fallback walk and wrong
  for a named path, so doctor re-stats a named path to learn why. One this
  user cannot reach or READ only WARNS, because that is a fact about the
  doctor run (the public-mode layout, as with the cert key), and the port
  checks then say "not checked" rather than grade the defaults (#1022), as
  config-dir does rather than probe as this user (#1023).
  The launcher's pre-setup row names the platform path through
  `buildDoctorDepsFor(path, true)`, never `--config`, so its absence stays
  "none found", ok, and a config there this user cannot read still leaves
  config-dir and the ports graded, as Setup's preflight grades them
  (#1023). `bridge init`'s preflight leaves the lookup nil, so
  config-file reports itself skipped and does not block the re-init that
  replaces a broken config. Since #1027 the port checks do not block it
  either: they recognise the bridge being replaced by the pid file in the
  data dir init writes, by attribution only (the "…over a config that is
  there and does not load" bullet). This bullet said a broken existing
  config "cannot block" that re-init until 2026-09-25, when the port
  checks still could: with the config unloadable the preflight graded
  7788 / 7789 with no pid file, and a bridge still live on them FAILed
  both. (#984, #985)

- **…and where it finds no config, tls-cert grades the pair in the data
  dir `bridge init` writes, as the port checks grade the ports it writes**
  (2026-09-29, backlog B61). config-file says "none found; the checks
  below use defaults", and tls-cert graded nothing there: it warned "no
  data dir set" on EVERY pre-init run (`16 ok, 1 warn`, the warn its),
  while init, run next, keeps a pair it finds in `<config dir>/data`
  (`initDataDirFor`) and its preflight FAILs a broken one. So a cert left
  without its key there read "all clear.", exit 0, and init then refused
  on `[FAIL] tls-cert partial state` (measured with the real binary);
  now doctor FAILs it too, and a fresh host reads `absent (init will
  mint)`, `17 ok, 0 warn`. The launcher's row does the same over a config
  it finds and cannot read, as Setup's preflight grades that dir over one
  (#1023's rule for the row;
  `TestMenuDoctorPreviewsSetupOverAnInstallThisUserCannotRead` compares
  the two lines). **A config that was named or found and not graded
  leaves no data dir**: tls-cert answers ok "not checked" and why (not
  readable, not there, does not load), #1022's rule, where it warned too;
  a run over one reports one warn fewer. `bridge init`'s preflight and the
  console always hand a data dir and are unchanged.

- **The image's `lsof` package is load-bearing — don't drop it to slim the
  image.** Alpine's own `/usr/bin/lsof` is busybox's applet, which ignores
  `-iTCP:<port> -sTCP:LISTEN -t` and lists every open file, and
  `isPIDListeningOnPort` searches that output for the pidfile's PID — so doctor
  would credit ANY occupied port to a running bridge (measured: a root-held
  `:8080` read `bound by our own bridge (pid 1)`, where the package reports a
  warn). (#984)

- **The HEALTHCHECK's connect-and-close is silenced at the LISTENER, never by
  making the probe speak TLS.** net/http logs every failed handshake and
  `bridge health` closes before any ClientHello, so each probe was `http: TLS
  handshake error from 127.0.0.1:…: EOF`: 2,880 lines a day, the M-SEARCH
  class. `handshakelog.Wrap` takes the RAW listener and returns the server's
  `ErrorLog`. For a peer on this host only (loopback, or source ==
  destination: `bridge health` dials a specific bound IP as-is, so it arrives
  FROM that IP), the listener records whether the peer's first answer was
  EOF, and the logger drops a line only on that evidence. **The text cannot identify the probe**:
  a client that sends a whole ClientHello (1,483 bytes from Go's) and then
  vanishes gets the byte-identical `: EOF`, and that one is a real failure.
  **Nor can a verifying probe replace it** (`InsecureSkipVerify` was refused in
  #485): checked against the cert on disk, it reports a live bridge DEAD
  whenever the served cert is expired, not yet valid, or rotated ahead of the
  restart, and logs `remote error: tls: bad certificate` per probe in each
  case, so the flood returns exactly when someone is reading the log. Kept
  lines go to `log.Print`, where a nil `ErrorLog` sends them;
  `TestEveryOtherHandshakeFailureIsLoggedAsBefore` compares against a
  nil-`ErrorLog` server rather than restating net/http's wording. Never wrap a
  listener that yields `*tls.Conn` (tsnet's `ListenTLS` does): http.Server
  asserts that type to find the handshake, ALPN and `r.TLS`. The console's
  public-mode TLS branch takes the same pair, since the launcher's
  `probeAdminRunning` and `waitForListen` hit it the same way, and **a new TLS
  listener takes it too.** (#986)

- **…and the servers' error log keeps no client address** (#1055). net/http
  prints the peer's address in a failed handshake, a recovered panic and the
  HTTP/2 connection errors, and the privacy page promises no client IPs for
  the phone-facing API: a phone with a stale pin, a cancelled endpoint probe
  and a scanner each left one in the journal. `handshakelog.Wrap`'s logger
  redacts every line it keeps (`RedactPeers`, anchored on the words net/http
  prints before a PEER and on the `->` of a socket error, the next bullet,
  so a listen address in an accept error stays), and
  AFTER the silent-probe check, which recognises the probe by that address.
  The tailnet server, whose listener yields `*tls.Conn`, takes
  `handshakelog.ErrorLog()`. `TestEveryServeHTTPServerRedactsPeerAddresses`
  requires every `http.Server` in the module to get its `ErrorLog` from
  handshakelog: in its literal, through a variable every assignment of
  which is a call into handshakelog, or by Wrap's assignment before the
  server is first served. It swept `cmd/bridge` alone until B604's second
  round (2026-10-31), when the DLNA MediaServer's server had no `ErrorLog`
  and the console's had none on plain HTTP, so a handler's recovered panic
  named the client it was serving (Codex on the integrated branch); it now
  also requires a server in each package that builds one (`cmd/bridge`,
  `internal/admin`, `internal/dlna`, `internal/player/openhome`). **A test that finds a log line by its peer address passes
  vacuously once the address is redacted**: the probe tests find the
  filtered server's line by the placeholder as well.

- **…and a kept line's REASON names the peer again, after the `->` of a
  socket error, which is redacted too** (2026-09-29, backlog B172). A
  handshake that times out or is reset, the commonest failure a phone
  produces, logs net's `*net.OpError` as its reason, and that names both
  ends of the socket: `http: TLS handshake error from <client address>:
  read tcp 127.0.0.1:7788->127.0.0.1:51786: i/o timeout`. Measured on
  macOS, Linux and Windows 11 over a stalled client, a reset before the
  ClientHello and after the ServerHello, a reset right after the
  ClientHello (the server's WRITE fails: `broken pipe` on macOS,
  `connection reset by peer` on Linux, `wsasend` on Windows) and the
  HTTP/2 preface of a reset h2 connection (the phone's own shape; logged
  on Linux and macOS, while Windows' h2 server counts `WSAECONNRESET` as a
  closed connection and logs it only verbosely): every one was
  `<local>-><peer>`, for a read and a write alike, since the OpError's
  Source is the local end and its Addr the remote, and gVisor's gonet (the
  tailnet listener's sockets) builds it the same way. So the tailnet
  server's `ErrorLog()`, which runs the same function, leaked it too.
  `RedactPeers` now also takes the address after `->`, and **every other
  place the line repeats an address a word or an arrow named as a peer**
  (one walk of the line, never inside a longer address): net's accept ignores a
  failed getsockname (fd_unix.go, fd_windows.go), and a socket error with
  no local end names the peer alone, `read tcp <peer>: …`, where only the
  words earlier in the line say what it is. **A lone address can also be
  the LOCAL end**: gVisor's socket has no remote address left after a
  reset, nothing names it, and it stays. **Don't redact every lone
  address after `read tcp`**, which labels the tailnet node's own address
  `<client address>`. **And an IPv6 zone runs to the `]` before the port
  whatever it holds**: Windows names a link-local zone after the adapter,
  spaces and parentheses included (`[fe80::…%Wi-Fi 4]:51195`, measured),
  and #1055's `\[[^\]\s]+\]` matched no such address even after "from ",
  so the whole line kept the peer. The part before `%` must be an IPv6
  literal, so a bracket in a panic value is not taken for one (a looser
  bracket swallowed `[x] happened at [y]:7`). The listen address before
  the arrow stays, and `isSilentProbe` still reads the raw line (its
  `: EOF` carries no arrow). **A leak check reads every address in the
  output, never only the place the fix put the redaction**:
  `TestEveryOtherHandshakeFailureIsLoggedAsBefore` drove the stalled shape
  since #986 and passed through #1055, because it looked for the peer only
  right after "from ". It now requires every address the wrapped server
  logged to be the server's own (a loopback client shares its IP, so the
  port tells them apart). `TestAnHTTP2PrefaceErrorKeepsNoClientAddress`
  (skipped on Windows, which logs nothing there) and
  `TestRedactPeersInASocketError`, whose rows are built from `net.OpError`
  and `net.TCPAddr` values so none holds a shape net never prints. The
  other `http.Server`s bypass handshakelog knowingly: DLNA's nil
  `ErrorLog` names a renderer in a panic line (the privacy page's
  disclosed DLNA exception), and the console's plain-HTTP modes see only
  loopback peers (a proxy's, in public mode).

- **`RedactPeers` walks the line once** (2026-10-12, backlog B246). The
  previous form scanned the whole line once per distinct address a word
  or an arrow had named. 40,000 distinct peers took 5.7 s. The addresses
  are collected, then one walk copies each named span and replaces a
  later repeat of the same text only where it stands alone (the previous
  byte does not continue an address, and the next byte is not a digit),
  which is what keeps `10.0.0.2:5000` from eating `10.0.0.2:50001` or
  `110.0.0.2:5000`. **The finder is a direct walk of the same pattern as
  `peerAddr`, not `FindAll`**: under the race detector the regexp
  interpreter spent 1.3 s of a 1.3 s call on those 40,000 matches, so a
  one-second bound could not hold while `FindAll` ran. `peerAddr` stays
  the spec; `peerAddressSpans` must return its group 2.
  **The zone is `%[^\n]*?` and ends at the first `]` that `:` and a
  digit follow, so a zone may contain `]`.** `from [0%]]:0` is one
  address. Stopping at the first `]` misses it: `FuzzPeerAddressSpansMatchThePattern`
  found that in under a second, and the seed is committed.
  `nextZoneClose` is one backward pass per line — each byte's next
  `]:digit`, or -1 when a newline comes first — and the zone reads its
  end from that table in O(1). Scanning forward from every open ` from [0%` walks the
  tail once per prefix (40,000 of them, 2.77 s). A newline ends the
  reachable close, so `[ab%\n]:1` is not an address. Without a `%` the
  `]` is still the next byte.
  `TestPeerAddressSpansMatchThePattern` is that lockstep.
  `TestRedactPeersOfThousandsOfPeersFinishesAtOnce` is the bound (under
  1 s, every peer replaced, idempotent).
  `TestALineOfUnclosedZonePrefixesFinishesAtOnce` is the unclosed-zone
  bound. The app twin is B239's linear parse.

- **Serve starts its player from the boot snapshot on a goroutine of its own, defers its stop after the watcher's stop and the store's close so the engine and the backend are joined, bounded, before either closes, and shares the data dir's lock with it (`dataDirHold`) while anything it started runs: a state write that outlives the stop, and a Run a panic ended, are the exceptions to the join** (B470 PR 4b3). `planServePlayer` decides once, from the boot snapshot (the player.md section "Player inside bridge serve"); a refusal adds no goroutine and no file, and the hotplug watcher's dormant service is as it was (on Linux; none off Linux). The order on every exit, a stop (exit 0) and a restart request (exit 75) alike: `bridgePlayer.stop` cancels the supervisor, which stops the engine's `Run` and waits for it at most `playerEngineStopBound` (`engine.ReleaseTimeout` + 5 s), then `Backend.Wait` at most `playerBackendWaitBound` (5 s), says what was left ("the device may still be held until the process exits" for an unconfirmed release or a call held in the kernel), waits for the library index's build ahead of the first lookup, which the player begins with the OpenHome surface and stops at once when the surface does not start, at most `playerWarmStopBound` (2 s; B470 PR 5a4, `openhome.md`), and closes its feed subscription; then the watcher's stop (its service on a context its stop alone cancels); then the store's close; then the lock. `stop` waits for the supervisor at most the sum of the player's bounds and a second: these two, the OpenHome surface's and its discovery's since B470 PR 5a2a, and since PR 5a4's warm the library index's build's (`servePlayerBounds`). **The one exception to the join**: `Run` can outlive its bound in a state write that does not return (its flush is synchronous and fsynced, and its shutdown waits for a reservation write and the queue writer), and a timed-out wait is an abandonment. The stop logs it and returns; the player keeps its share of the lock (`dataDirHold`), letting go only once its supervisor and `Run` have both returned. Production `main` exits when `runServe` returns (`os.Exit(run(…))`; `run` → `serveCmd` → `runServe`), so the writer ends with the process and the kernel releases the lock with it, with no instant between an unlock and the exit; a serve started again in the same process (the launcher menu, the tests) is refused the lock until the write ends. A backend call held in the kernel holds the DAC, not the data dir, and takes no share. A write of the player's DSD state does (B762, 2026-11-07): the backend counts each write it starts (`recordDSD`) and the silent probe's goroutine, which may start one, among its writes (`playback.Backend.DSDWrites`), and `settle` lets go of the player's share only once those have returned too, saying once that a write past the stop's bound keeps it ("a write of the player's DSD state did not finish within the stop's bound: the player keeps its share of the data directory's lock until it ends"); the supervisor's asks end with it (red before: the share was let go once `Run` returned, an evidence write held). Since round 2 (2026-11-07, backlog B780) `settle` closes those writes once `Run` has returned (`Backend.CloseDSDWrites`, in the step that reads those under way, under the lock that counts them and the backend's goroutines) and waits on the channel it returns, so a write that a goroutine the stop abandoned asks for later, a session's open the kernel held past the stop recording its driver_accepted once it lands, is never made, and is said once (red before: written after the gate). And the stop says each kind of goroutine it left past its bound for what it holds, from one reading (`Backend.Running`): the line above whenever a write runs, and the device line whenever any other goroutine of the backend's does, both where both run (red before: a write and a control read held in the kernel were said as the lock alone). **The second exception** (round 2, Codex): a panic on the goroutine running `Run` skips Run's shutdown, which is what waits for those writes, so the player keeps its share for good (`playerRun.panicked`, `settle`, logged), and in this process the data dir stays locked; production's exit releases it. Release of the DAC is attempted separately (B523): for a Run a panic ended, the supervisor's shutdown has the backend release every session it holds (`releaseAll`, `Backend.ReleaseAll`) within `playerBackendWaitBound`, the bound its `Backend.Wait` shares, before that wait, and logs that the device is free, or a Warn that it may still be held. The earlier watch line says only that the backend is asked to let go; it cannot promise the bounded attempt will succeed (B523 round 2). Serve also hands the player the holder's `Changed` and `livePlayerSettings`, the watcher's own reading of the player block, which its output reports follow (player.md). **Don't defer the player's stop before the watcher's or the store's, don't wait for the engine or the backend without a bound, promise successful device release before its outcome, release the data dir's lock while the player's engine, or a write of its DSD state (B762), may still write there or before those writes are closed to any asked later, or let the stop's line for a write left running (the lock kept) stand in for its line for any other goroutine left (the device held).** `TestServeStopReleasesThePlayersDACWithinItsBounds` (the release confirmed, the DAC closed, and the journal's order: the player shut down before the watcher stopped), `TestServeRestartReleasesThePlayersDACWithinItsBounds`, `TestServeStopWithAPlayerCallHeldInTheKernel`, `TestServeStopWithThePlayersStorageStalled`, `TestServeStopsThePlayerBeforeItsWatcherAndItsStore`, `TestAPanicOnTheEnginesGoroutineKeepsItsShareOfTheLock`, `TestAPanicOnTheEnginesGoroutineLetsGoOfTheDAC`, `TestServeKeepsTheDataDirLockWhileTheProbesEvidenceIsWritten` (B762), `TestAStopBesideAHeldWriteAndAHeldReadingSaysBoth` (its round 2) and `TestOnlyServeAndTheHarnessBuildThePlayer` (bridge doctor and the console's doctor build no player) pin it.

- **Serve installs the console's view of its player (`newConsolePlayer`, `admin.Deps.PlayerOutput`) beside GET /v1/outputs' view, over the same boot plan, `bridgePlayer` and `bridgeOutput`, the boot snapshot, whether it holds the data dir's lock and its player-state preflight, so the page's pending changes are `planServePlayer`'s answer on the live config** (B601, 2026-10-31). `runServe` builds it right after `apiSrv.WithBridgeOutput(playerView)`, from `playerPlan`, `player`, `playerView`, `cfg`, `opts.playerGOOS`, `lockErr == nil`, `playerStateErr`, `opts.playerTrees` (the zero value is `hostTrees`) and the manifest store, and hands it to the console as `Deps.PlayerOutput`. Its status reads the boot plan, `bridgeOutput.Facts` (the element's facts: one engine snapshot and the bounded DAC read), the engine's snapshot after `ready` (the transport, the occurrence heard and its position), the hotplug feed's latest resolution of the boot binding, and the live config the console hands it; the next start's decision is `planServePlayer` on that config (or the boot's player-state refusal again, which only a start can find gone), and the pending list is its difference from the boot plan. The track heard is named through `bridgePlayer.res` (`library.Resolver.StoredPath`, then the store's row), looked up once an occurrence within 500 ms. A DAC listing is one reading of the box at a time (`consolePlayer.read`: 3 s, its slot let go only when the reading returns, so a read stuck in the kernel holds the next back rather than doubling it), bracketed by a reading of sysfs's identities before /proc as `readPlayerDACObserved` is (a card whose unit or devnum moved between the two is set aside as transient, and so is one whose devnum either reading could not read, saying so; a transient card's /proc id and name, which the list shows, are redacted of both readings' serials and ports, as a USB row's are of its own), and refused whole when it is not whole (`CardsComplete`, `Partial`); each USB card's playback endpoint gets a token (128 random bits, 10 minutes, the newest 64 kept) for the unit as that reading read it, its devnum included, and the binding each kind builds there (`binding.For`), and a choice reads the box again, in the write's config turn just before the save, and requires the same unit (`binding.SameUnit`) at the same devnum building the same binding (`hotplug.SameBinding`). A transport row plays only while the player's output is open (`outputOpen`: the live config withholding nothing, GET /v1/outputs' element not unavailable, the engine's output report available): the engine runs on after the player is turned off, another DAC is chosen or its DAC is unplugged, and plays nothing then (the PR's review). Since B1029 (2026-11-26) the table has four rows, pcm, dop, native and converted: each DSD row's Set to is the choice GET /v1/outputs publishes for the bound DAC (`dsdChoiceText`: `dsdMode`, with `dsdDAC`'s cap and whether the choice is the DAC's own or the bridge's default, and on the DoP row `allowDoP`, never `dsdDAC.choice.dopConfirmed`, which a profile that heard DoP leaves false), and none published for a player GET /v1/outputs does not list; its rates are the set's (the tuples on DoP's and native's rows, each converted rate on the converted row with the PCM it becomes, its rate and bits); and what the DAC takes for a conversion is the bound DAC's published convert option. The boot snapshot's legacy DSD keys, which decide nothing since B728's cutover and which the table read until then (a fresh install's rows said `dsdMode off` while DSD played, and a converted rate showed on no row), are read nowhere for it, and no converted rate is listed on a row but its own. **Never let the view write the config, start, dial or probe MPD, hand a serial out but as its label, read `eng` or `res` before `ready`, read the box but through its one bounded, bracketed reading at a time, call a transport playable while the output is withheld or gone, set a DSD row to anything but the choice GET /v1/outputs publishes for the bound DAC (never the boot snapshot's legacy DSD keys), or list a rate the player converts to PCM anywhere but its own row.** `TestAFreshStateSaysItsChoiceNotTheBootKeys`, `TestADACThatPlaysDSDOnlyConvertedSaysSo`, `TestACappedChoiceGivesEachRateItsRow`, `TestAChoiceWrittenThroughTheRouteShowsAtTheNextRead`, `TestTheTransportsSetToIsWhatTheOutputsBodySays`, internal/admin's `TestTheOwnersPlayerPageShowsEachTransportRow`, `TestTheConsoleShowsTheRunningPlayer`, `TestTheConsoleSaysNothingPlaysOnceTheDACIsUnplugged`, `TestTheConsoleTurnsAPlayerOnForTheNextStart`, `TestTheConsoleOffersNoPlayerOffLinux`, `TestTheConsoleListsEachPlaybackEndpointOfTheBox`, `TestAUnitSwappedWhileTheBoxIsReadIsNotOffered`, `TestAUnitWhoseEnumerationCannotBeReadIsOfferedNoToken` and `TestTheTokensAreBounded` pin it.

- **Serve's player gates the console's test tone (B601): the console's view's `Tone` asks the backend only for a player that runs, stopped with nothing pending, its output known and available, nothing withheld on the config the route loaded once and no stream open, from one engine snapshot and one `Facts` read, each refusal its own word, and a tone never makes `Sounding` true; the supervisor shuts the backend's gate before `send` hands the engine a report that takes the output away or names a unit change, and at a stale snapshot, and opens it once the engine has taken an available report and the snapshot, reported first, is fresh; `CloseTones` runs as serve's stop begins and first in each teardown, the player's stop and its shutdown, and serve closes the tones before it ends the console's requests (B1033).** (2026-11-15.) The console's view (`consolePlayer.Tone`, `serve_player_tone.go`) asks the running player's backend for a tone through an optional interface (`toneBackend`: `Tone`, `ToneOutput`, `CloseTones`, `ToneStatus`), as `closeDSDWrites` asks its own, so a backend without it, a boot test's stand-in, plays none (`player_not_running`). Its checks, in this order, read one engine snapshot, the config the route loaded once (`PlayerOutput.Tone` takes it, as `Report` takes its live config, so the withholding is judged on the config the route's refusals were) and one read of the backend's observation (`Facts`): a player serve started and running, its engine not stopped (`player_not_running`); no release unconfirmed (`release_unconfirmed`); no maintenance (`player_busy`); nothing sounding, starting or held paused (`player_sounding`); stopped with nothing pending (`player_busy`); nothing the live config withholds (`withheld`); its output known (`output_unknown`) and available (`output_unavailable`); no stream open in the observation (`player_busy`). Then the backend's `Tone` on the request's context, whose slot and gate decide again in one step: a play begun since the view's look holds a record that refuses the tone, or meets it in its hold and ends it. `Sounding` and `Withholds` are unchanged, so a tone never makes the console's writes ask for the operator's go-ahead (`would_interrupt`), and a write that withholds the output while a tone plays answers `interrupted` false, the gate's shut ending the tone `withheld`. The gate's rule is `output.md`'s; the supervisor keeps its half (`toneGate`: `avail`, the last report the engine took was available; `fresh`, the latest snapshot was; `open`, as it last set it), and its watch loop reads a snapshot's freshness first (`toneSnapshot`, before `p.dsd.resolve` and `p.report`), then the report (`send`: `toneShutFor` before the engine hears it, `toneRefused` when the engine refuses it, `toneTaken` once it took it), then `toneOpenIfDue`, so an open is judged against the snapshot processed and the report taken. `TestTheSupervisorShutsTheToneGateBeforeTheEngineHears` records each gate call with the engine's output generation as it is made: the first report and the open after it; the player turned off and on, another DAC chosen and chosen back (a shut before each withholding report, an open after each restated one); an unplug; the DAC plugged in again and re-enumerated while available (a shut `output_changed` before each unit-changed report, an open after); a stale republish and its recovery at the same generation (a shut and an open, no report); and stale snapshots whose recoveries find the DAC gone or re-enumerated (no open before the report's shut). `CloseTones` runs as serve's stop begins (`context.AfterFunc` on serve's context, set right after the player starts), so a tone that plays answers `serve_stopping` while the console still serves and none is counted from then on; and again first in both teardown defers, before `refuseOpenHome`, first in `bridgePlayer.stop`, and first in the supervisor's `shutdown`, for an engine that stopped on its own; `closeTones` asks nothing of a player not ready, which admitted no tone. That close as the stop begins runs on a goroutine nothing joins, and the console's requests all end at `adminCancel` (the console's `BaseContext`), a defer registered after the teardown's and so run before it: a tone in the slot answered `request_ended`, its first cause, through the console (2026-12-04, backlog B1033; once in a local `make test` and once on CI's macOS leg, and every time once the close as the stop begins was held until another close had begun). Serve now defers `player.closeTones()` right after `defer adminCancel()`, so it runs before it, and again right below `defer ml.Close()`, so the close also comes before the mDNS responder stops, after which a tick of the console's home-network loop reads the `.local` name gone and retires that socket, ending its requests; the close as the stop begins stays. The order is the claim, not the word: a tone in the slot answers its first cause, `serve_stopping` for a live tone whose stop is confirmed, and the backend's can answer `stop_unconfirmed` past `ToneStopWait` or `release_unconfirmed`. Two windows stay open. The console retires its home-network socket itself when its loopback socket stops serving (`admin.Server.ServeListener`'s `AbortConsoleLAN`), before `runServe` hears of it, and on the production path `admin.Serve` binds that loopback socket itself, so no line of `runServe` can close the tones first. And `closeTones` does nothing for a player not ready yet, whose supervisor runs on a context of its own and can publish its backend and readiness after the last close before `adminCancel`, a window only a fence at readiness would shut. `TestServesStopClosesTonesFirst`'s console case holds the first close until another has begun and has the tone read its end only once its request has ended, and the stand-in's tone answers its first cause, as the backend's does; the record is `ops/engineering-log/2026-12/2026-12-04-b1033--fix-b1033-tones-close-before-console.md`. **Don't open the gate before the engine has taken an available report, judge a tone on a second read of the config, let `Sounding` or `Withholds` count a tone, close the tones after the OpenHome surface's stop, or end the console's requests before the tones are closed.** `TestTheConsoleViewAllowsAToneInOneStateAlone`, `TestTheConsoleJudgesTheToneOnTheConfigTheRouteLoaded`, `TestTheSupervisorShutsTheToneGateBeforeTheEngineHears`, `TestAWithholdEndsTheToneAndTheWriteAnswersNotInterrupted` and `TestServesStopClosesTonesFirst` pin it.

- **Serve starts the player's hotplug watcher on Linux once the live config holder exists, and its teardown cancels and joins it** (B470 PR 4a2): `startPlayerHotplug` runs the `hotplug.Service` on the holder's `Load` and `Changed`, reading the box through `hostTrees` (a boot test's `serveOpts.playerTrees` in their place), so the player turned on or off, or its binding changed, while serve runs starts, stops or re-reads the watch; the service runs on a context its stop alone cancels (since B470 PR 4b3: on serve's own it stopped as the shutdown began, before the player its reports feed), the stop waits for it within `shutdownGrace`, and the service itself returns within its watch's stop deadline. Off Linux nothing starts. `serveOpts.playerGOOS`, `hotplugSource` and `hotplugBoot` let a boot test stand in for Linux, run the watcher on a source that hears nothing, and wait on the decision; `hotplugObserve` and `hotplugTiming` hold its readings and stretch its stop. The watcher reads the player block through `livePlayerSettings`, which serve's player reads too, with the OpenHome port clash judged on serve's boot snapshot (`playerHotplugWiring.BootConfig`, `config.PlayerEnabledAsBooted`; B612's second round), so neither the opt-in nor a listener's address reaches the watch before the next start. The console's Player page changes `output.player` while serve runs (B601: its switch and its DAC choice, and B612's OpenHome switch, through the holder). `TestServeRunsThePlayersWatcherWhileThePlayerIsOn`, `TestServeStartsNoPlayerWatcherOffLinux`, `TestServeStartsThePlayersWatcherWhenTheConfigTurnsItOn`, `TestThePlayersWatcherStopJoinsItsService` and `TestALiveClashWithTheOpenHomePortLeavesTheRunningPlayerAsItIs` pin the wiring. Rules in `player.md`.

- **Serve starts the loopback track route from the MPD gate and stops it before the store closes, and the console's doctor reads the player checklist from the serving process** (B473 B2c; the bridge's own player's gate, B470 PR 5b, starts and shows neither): the gate is asked once at boot and `OnActive` covers an MPD that appears later; the route's `Enabled` is `apiSrv.LocalOutputsActiveNow`, so every request asks the gate's answer as it stands and none dials MPD; the checklist source reads `apiSrv.Resolver().Roots`, the route's own `BaseURL` and `StartErr`, and the auth store's `List`; `adminDoctorRunner` takes `checklistDoctorChecks` over the serving source, never `bridge doctor`'s one-shot builder; `serveOpts.localOutputsGOOS` and `outputLoopbackBoot` let a boot test stand in for Linux and wait on the boot decision instead of polling. `TestServeAsksTheGateOnEveryLoopbackRequest` and `TestServeChecklistReadsTheLiveRootsAndTheRoute` pin the wiring. Rules in `output.md`.

- **Serve's updater reads `update.checkEnabled` off the live holder (`Options.CheckEnabled`) and is told of a console save's change once it is published (`admin.Deps.UpdateChecksSwitched`, `Updater.ChecksSwitched`); `serveOpts.updateReleases` points a boot test's updater at a releases API of its own; a start's crash and boot rollbacks and the console's Roll back run with the switch off; the console's off is asked of `admin.Deps.UpdateChecksOffSave` (`updateChecksOffSave`: `updater.LockForChecksOff`, then, where the lock is held, `updater.ChecksOffRefused` over the binary serve runs as and the settings it loaded, a refusal logged at Warn by its kind, an install marker it could not read, beside a backup or a failed lookup of one, in a line of its own that names no path; its wait behind another open's hold of the install marker's lock as serve's `updater.ChecksOffWait` says, which serve builds beside its updater: whether it is the bridge's Windows service (`serveOpts.asWindowsService`: `isWindowsService`, but where a boot test stands in for the service through `serveOpts.windowsService`), its version, and its own updater, which `serveOpts.updaterBuilt` hands a boot test standing in for an install of serve's own, backlog B831)** (B761; the rollbacks' cases its round 2, the off's ask its round 3, the marker's its rounds 4 and 5; the wait's B831). **Don't take the switch at boot, ask it in a rollback, or wire the console's off without that ask.** `TestServeTurnsUpdateChecksOffLiveAndShowsNoUpdate`, `TestServeStopsAnUpdateCheckUnderWayWhenChecksGoOff`, `TestAConsoleSaveKeepsTheFilesOwnUpdateCheckSwitchThroughServe`, `TestAStartsCrashRollbackRunsWithUpdateChecksOff`, `TestAStartsBootRollbackRunsWithUpdateChecksOff`, `TestTheConsolesRollbackRunsWithUpdateChecksOff`, `TestTheConsolesOffWaitsForTheInstallMarkersLockAndLandsAfter`, `TestTheConsolesOffWhereTheInstallMarkersLockIsNotKept`, `TestTheConsolesOffIsRefusedWhileACrashRollbackWouldPutBackABackupThatRefusesTheKey`, `TestTheConsolesOffOverAnInstallMarkerThatCannotBeReadIsRefused`, `TestTheConsolesOffOverAMarkerItCannotReadIsSavedWhereNoBackupStands`, `TestTheOffsAskSaysWhatRefusedItInTheLog`, `TestTheConsolesOffBehindAnotherProcesssInstallOnTheWindowsServiceIsRefusedAtOnce`, `TestTheConsolesOffBehindTheInstallMarkersLockWaitsWhereItIsNoOtherProcesssInstall` and `TestATestProcessIsNoWindowsService` pin it.

- **A rollback at a start whose put-back left no binary at its path keeps the rollback's record and names the rename that puts the binary back, and the start ends before it would write: the crash rollback's before its admission (exit 1, `crashRollbackEndsTheStart`), the boot's after its housekeeping (exit 1, `maybeRollbackOnBoot`'s error); the early rollback's start refuses its settings as before** (2026-11-15, backlog B898; the rules are `config-lifecycle.md`'s B898 bullet). **Don't let a start reach its admission, or go past its housekeeping, with no binary at its path.** `TestAStartWhoseCrashRollbackLeavesNoBinaryEndsBeforeItsAdmission`, `TestABootRollbackThatLeavesNoBinaryEndsTheStart` and `TestAnEarlyRollbackThatLeavesNoBinaryKeepsItsRecord` pin it.

- **`bridge fingerprint` takes `--config` and follows its switch while a lookup run runs: `BRIDGE_ENRICH_ENABLED`, else the file `--config` names (one that is not there refuses), else the file at the default path, else on, read as the run starts and then once a second by one goroutine started right after that read, before the key check and the fpcalc probe (`fingerprintSwitch.follow`), which ends the run's context at the read that finds the switch off, or finds a config it read gone or no longer loading; the run then exits 1 in the refusal's words, and its client and its context ask only the last read's answer** (2026-11-07, backlog B617's third and fourth rounds; `enrichment.md`'s B617 bullet). **Don't read the switch once, follow it only once the probe is done, take a `--config` file that is not there for on, re-read the config at each ask, or let a config found at the start that is gone read as the default.** `TestBridgeFingerprintReadsTheConfigItIsGiven`, `TestBridgeFingerprintFollowsItsSwitchWhileItRuns`, `TestBridgeFingerprintFollowsItsSwitchFromItsFirstRead` and `TestTheFingerprintSwitchIsReadAtMostOnceASecond` pin it.

- **A sweeper's `enabled` predicate fails CLOSED on nil**, and the gate check
  belongs in the loop's callback, not buried in the pass. `analysisSweeper.active()`
  returns false for a nil sweeper or a nil predicate; `runFingerprintSweeper`'s
  `enabled` reads the other way, a nil one letting the pass run
  (`enabled != nil && !enabled()`), and is its own call, while its
  `enrichmentOn` fails closed, as every switch `enrichgate` asks does (the
  bullet below): a nil one runs no pass and records none
  (`TestNoSwitchIsOffForTheSweepAndTheCoverRefresh`). A disabled pass records
  NO status, so the Jobs card keeps its last real breakdown.

- **Serve's harvest cover adapter (`atlasCoverRefetcher`) asks `enrich.enabled` before each refetch and runs it on the switch's context, and a refetch the switch stopped is `atlasharvest.ErrCoversPaused`, never the miss a CAA answer is, and a refetch whose cover the premium fetch's write committed is got whatever the switch says by then, so the harvest settles it; the adapter's switch, and the fingerprint sweep's `enrichmentOn`, are off when nil, as every switch `enrichgate` asks (unlike the sweep's `enabled`, the bullet above)** (2026-11-06, backlog B617, round 3 for the nil, round 5 for a committed cover; `enrichment.md`'s B617 bullet). **Don't answer a switched-off refetch (false, nil): six of those drop a pending cover; don't answer a committed cover with a pause, which fetches it again; and don't read a nil switch as on.** `TestTheCoverAdapterAsksAtlasNothingWhileEnrichmentIsOff`, `TestTheHarvestRunsWithEnrichmentOff`, `TestNoSwitchIsOffForTheSweepAndTheCoverRefresh` and `TestAPremiumUpgradeWrittenAfterTheFlipIsGot` pin it.

- **`flag.Parse` stops at the first non-flag argument, so an unguarded
  subcommand silently WIDENS its scope.** `bridge enrichment retry
  Artist/Album` parsed with `--path` empty, and an empty scope is the whole
  library: a whole-library `enriched_at` reset and a delta to every paired
  device in place of one album. `library remove` had guarded this since PR #78.
  Any command whose empty scope means "everything" needs `fs.NArg()`.

- **Feature gates on a mutation handler run BEFORE path resolution and the
  folder walk.** Both checks depend only on the decoded body, and a request that
  will be refused should not first cost a recursive `WalkDir`. Asserting on the
  refusal STATUS cannot catch the ordering — 503-before and 404-after are both
  "refused"; assert on which one comes back for a nonexistent path.

- **Serve builds the console's control of its player (`newConsoleControl`) beside the console's view, hands it the DLNA listener once that starts, and stops it, its publisher and operations joined within their bound, after the player's stop and before the store closes, in both teardown paths, the closed engine's facts (`playerClosedFacts`) kept for its barrier (B634).** The player's stop answers every step an operation waits on (`ReasonClosed` at the latest), so the control's join, bounded at 2 s, finds them ended; past the bound it says so and abandons them, the process's end ending them. The facts are the four the shutdown establishes: Run returned within its bound, the release of every session after a panic answered nil, the backend's Wait left no device goroutine, and the snapshot holds no unconfirmed release (`playerClosedFacts.Silent`). **Don't stop the control before the player or after the store.** `TestAPlayerTurnedOffIsNotOfferedJustAfterTheRestart` and `TestALongListIsWindowedThroughTheConsolesRoute` run it through serve.

- **Every way out of serve retires the console's home-network socket first, and its first attempt waits for the mDNS responder's start** (2026-11-23, backlog B989's second round): runServe opens the plan before the console's goroutine (`admin.Server.PrepareConsoleLAN`) and makes its first attempt once the responder's start has answered (`BeginConsoleLAN`, the banner's line after it), so the first reading holds the `.local` name exactly while the responder runs; a loopback bind that fails, a handed console listener serve refuses and the loopback socket's failure retire it through `AbortConsoleLAN`, and the shutdown through ServeListener's stop, each within the console's one window, which joins every retirement under way, a failure's included. **Don't return from a way out of serve with the socket open, make the first attempt before the responder's start has answered, or let the stop finish while a retirement is under way.** `TestALoopbackBindThatFailsRetiresTheLANSocket`, `TestAHandedConsoleListenerThatIsRefusedRetiresTheLANSocket`, `TestAShutdownJoinsAFailuresRetirementUnderWay` and `TestTheConsolesFirstReadingFollowsTheResponderStart` pin it; the record is `ops/engineering-log/2026-11/2026-11-22-b989--feat-b989-lan-console.md`, its round 2.

- **`bridge backup` prunes by the config's retention (`cfg.Backup.EffectiveKeep()`: -1 off, 0 or none 7, `BRIDGE_BACKUP_KEEP` over the file), as serve's ticker and the console do, unless `--keep` is given, told by `fs.Visit`, never by its value (0 or less off); that one value is the prune's and its report's** (2026-11-26, backlog B1035). **Don't give the flag a default that stands in for the config's, decide by its value, or report a retention the prune did not apply.** `TestBridgeBackupPrunesByTheConfigsRetention` and `TestBridgeBackupsKeepOverridesTheConfig` pin it.

## Scanner, deletion passes, and manifest writes

- **Shutdown joins every background writer**, and the wait must be written
  INLINE in the defer, never routed through a variable assigned later in
  `runServe` — the first tracked goroutine starts ~1200 lines before the end, so
  an early return leaves it nil and lets a live writer race `Store.Close()`.
  Both this wait and the watcher's are grace-BOUNDED; a wedged writer degrades
  to a log line, never a hung exit. A writer includes a goroutine whose CHILD
  PROCESS writes files: the Tailscale auto-pilot's `tailscale cert` was the one
  unjoined writer in `runServe` until #997 (the `cmd/bridge` section below).

### B544 — retire the unchecked UUID minter (2026-10-26)

- **`backup.EnsurePlayerUUID` is the sole UUID minter; the retired config minter must not return.** Its reservation writer checks the medium before UUID publication; keep minting tests in backup's tests to avoid config's import cycle, including v4 shape, persistence, non-file kinds and a refusing medium leaving no final UUID on either attempt (B544).

The symbol census found only tests calling `config.EnsurePlayerUUID`, so
it was retired; serve and bind already use the checked backup minter. Keep
`config.WritePlayerUUIDFile` for that minter and restore. Round 14 above
records why the reservation writer checks the medium before publishing the
UUID. Backup's external tests hold v4-shape, persistence, permission and
malformed-identity coverage, avoiding config's import cycle.
`TestPlayerUUIDRefusingProbeLeavesNoIdentity` checks probe counts and no
final UUID on both attempts; publishing the UUID before the reservation
makes both attempts fail. `TestPlayerUUIDMinterRefusesNonFilesAtOnce`
covers a named pipe, a link to one, a link to a character device and a
directory: within five seconds, an error other than `fs.ErrNotExist`, no
identity, and the same node and mode. A plain-open negative control fails
both FIFO rows; the restored test passes all four under `-race`. The
B544/B520 entry in `ops/engineering-log.md` records both controls.

## Shared Source discovery lifecycle (B470 PR 5a2b)

Serve constructs its sole socket-free SSDP subsystem before starting either
owner. `servePlayerWiring.SSDP` and `dlnaWiring.SSDP` carry the same instance.
No device means no SSDP sockets or workers; DLNA off does not gate Source.
The Source's eligible interfaces are independent of the MediaServer's picker.
Its initial incarnation zero shares a listener when the interface overlaps.
The boot snapshot still gates the surface; live player-disable only withholds
output. Failed/refused/disabled players publish no Source.

The full lifecycle closure is deferred after the UPnP upstream stop, so it
runs first under LIFO: MediaServer withdrawal and HTTP stop must precede the
resolver teardown its routed file handler depends on. A player-only early
fallback refuses/stops the player if that closure was never registered.
The full closure refuses Source first, withdraws the MediaServer
and Source, then calls shared Close, all with the same absolute five-second
SSDP deadline. Cancellation of serve's parent ends normal sends but leaves
byebye possible. HTTP receives separate deadlines afterward; the player's
surface stops before its engine/backend, before the watcher/store/lock. The
player's outer stop adds DiscoveryStopBound independently of Limits.StopBound.
Publication of a new surface and refusal serialize under the player lock;
no late start can escape a stop that found no surface yet.

The instance `serveOpts.ssdpNetwork` seam reaches the real subsystem, while
`dlnaNetwork` supplies synthetic pick/gather/inventory and a held HTTP listener.
Defaults retain production selection and host transport. The new serve tests
use in-memory HTTP, fake SSDP, an empty hotplug observation and the real engine;
no audio tree read or PCM open is needed. Tests count memberships and packets
for off/Source-only/MediaServer-only/both/disjoint/failed/refused configurations,
strict capability failure beside MediaServer, repeat serve generations with
stable identity, and park withdrawal to observe both 503 and a live engine.

### Round 2: teardown order and non-vacuous observers

`TestServeStopsDLNABeforeItsUPnPResolver` records the MediaServer's actual
byebye write, its HTTP listener's close, and the upstream stop boundary through
an instance seam. Before the fix it recorded UPnP first. Moving the full
teardown to DLNA's slot makes the order byebye, HTTP close, UPnP stop, while
retaining refusal, both withdrawals, shared Close, DLNA HTTP stop and player
stop inside the closure. The early fallback runs only if the full closure did
not run.

The 50 ms blocked-write case in
`TestServeDiscoverySharesOneShortShutdownDeadline` checks bounded release,
not equality of budgets: four fresh 50 ms budgets fit under its 500 ms bar.
Its `same-absolute-deadline` case now records SetWriteDeadline's value at
every byebye write, requires both Source and MediaServer, and compares those
absolute deadlines. Fresh per-owner contexts fail that assertion.
`TestServeDiscoveryRestartsWithStableIdentity` waits for alive packets,
requires a nonempty Source identity in each generation and checks every
byebye USN. Replacing Source's NT or corrupting byebye USNs fails it.
`TestServeSharesDiscoveryAcrossItsEligibleDevices` checks the start channel
and bind history after serve stops; eligible cases prove a real bind is seen.
A control injects real late surfaces through the upstream-stop seam for the
disabled/refused/failed cases: all three fail the settled-state assertions,
where the old immediate nonblocking check observed nothing.
## Live backup reads across rename (B470 PR 5a0, Round 9)
- **A live backup retries Windows sharing/access failures while opening files replaced by rename, with atomicwrite’s bounded, cancellable backoff; persistent errors still refuse it.** **Only a reservation refused as data gets backup’s player reset advice; cancellation, an expired context and file-access errors never do. Exhausted sharing/access retries say the file was busy and to retry the backup.** `Snapshot` reads a reservation while the engine may refill it asynchronously (`ahead` → `reserveWrite` → `writeReservation` → `WriteBytesDurable`). The writer closes its staged descriptor before rename; neither it nor `readLimited` leaks a reservation handle. A rename or a Windows scan-on-close handle can nevertheless conflict with the reader's open. Closing the test's engine before backup would remove the live-backup case, not fix it. Production currently refuses the player on Windows because directory fsync is unavailable; the Windows fixture supplies that barrier, but backup also reads files other live writers replace there.
  `atomicwrite.ReadWithRetryCtx` shares `RenameWithRetry`'s five-attempt schedule (0, 50, 100, 200, 400 ms; 750 ms total sleeping). Only Windows `ERROR_SHARING_VIOLATION` and `ERROR_ACCESS_DENIED`, including wrapped errors, retry. Other platforms and other errors return at once. The context interrupts backoff; exhausted errors keep their cause. Snapshot uses it for the live reservation, the freshly renamed UUID copy it rereads to stamp that reservation, and source stats/opens, including player UUID, tokens, config and account files. The copy still streams and commits once; no queue is backed up. A persistent unreadable reservation refuses backup; a captured UUID without a floor requires retry.
  `TestSnapshotRetriesAHandleHeldAcrossRename` uses the existing rename seam to hold a real Windows staged-file handle that permits rename and denies read. It verifies the unprotected open returns the sharing violation, then releases the handle only when the snapshot's context is consulted for backoff: no timer can release it before the failed read. Reservation, source UUID, captured UUID and tokens cases require captured bytes and both floors. A read error on the captured UUID refuses backup after retries rather than silently omitting the mark; a malformed UUID still keeps the existing no-mark policy. `TestSnapshotRefusesAReservationStillHeldOrCancelled` keeps the handle through exhaustion or cancellation and requires the failed snapshot to be removed. `TestReadRetryWindowsErrors` checks both Windows codes; `TestReadRetryBoundsAndCancellation` checks the shared schedule and cancellation on every platform; `TestReadRetryKeepsPermanentErrors` keeps absence and malformed data immediate.
### Round 10 — reset advice requires invalid reservation data
A shutdown cancellation in the Windows backoff used to reach the same advice
as malformed reservation data. An exhausted sharing retry also recommended
permanently giving up the identity, though neither established damaged data.
`ReadWithRetryCtx` now wraps `ErrReadBusy` and the last Windows error on
exhaustion; cancellation/deadline errors stay plain. `Snapshot` names
`player-ids.json` and the cause without reset advice for cancellation,
deadline expiry or a filesystem `PathError`. Busy errors also say to retry
the backup. A reservation read successfully but refused as data (malformed,
unsupported version, invalid UUID or excessive size) retains the reset advice.
A captured UUID without a floor now refuses too; all these errors remove the partial snapshot. `ERROR_ACCESS_DENIED` remains retryable: replacement or
delete-pending files can return it during the swap, with the same bounded
schedule as sharing violations.
`TestSnapshotRefusesAReservationStillHeldOrCancelled` now checks held,
cancelled and expired cases for no reset advice, the file and cause, and
busy/retry wording on exhaustion. `TestUnreadableReservationAdviceResetsIdentityAndQueue`
requires no reset for a backup's file-access error and retains the complete
advice for malformed data and an unsupported version. Restore's existing
refusal policy is unchanged. `TestReadRetryWindowsErrors` requires the busy
marker on exhaustion of either code and its absence on cancellation/expiry.
Windows tests are cross-compiled here; their native execution remains a
Windows-runner check, distinct from portable race-test results.

## Backup source opens (B525 round 2, 2026-10-24)

- **Every backup source copied by `copyFileCtx` opens through
  `fsutil.OpenAsFile` inside the sharing-violation retry: a named pipe is
  refused at once, naming the file without its value, and the partial
  snapshot is removed. Don't replace this with a plain open; keep missing
  optional sources skipped.** The live capture of `player-uuid` did not
  use `ReadPlayerUUIDFile`: it copied bytes first and parsed the snapshot
  copy afterward. Round 1 guarded only the parser's open. The copy now
  refuses a FIFO at the live identity, tokens, certificate, key, YAML,
  console account or Atlas state through the same open inside
  `atomicwrite.ReadWithRetryCtx`. The opened descriptor decides its kind;
  the earlier stat remains only the optional-source skip. The existing
  snapshot cleanup removes the partial directory on refusal. Restore uses
  the same helper for ordinary snapshot files and still round-trips them.
  `TestSnapshotRefusesALivePlayerUUIDPipeAtOnce` and
  `TestSnapshotRefusesALiveTokensPipeAtOnce` pin prompt refusal, the
  `*fs.PathError` around `*fsutil.NotAFileError`, the exact value-free
  message, the unchanged source pipe and the absence of a snapshot directory.
  With the plain open restored both tests fail after five seconds; the
  fixture then releases and joins the blocked snapshot.

## bridge.yaml's lock in the CLI and serve (backlog B506, 2026-10-24)

- **A command that takes both the data dir's lock and bridge.yaml's takes
  the data dir's first (`holdDataDirForMutation`, `lockServeDataDir`) and
  bridge.yaml's inside it: bind, restore (in `backup.RestoreWithOptions`,
  before its first write, to its last write, bridge.yaml written through
  the turn's `SaveBytes`, its epoch minted after: B653 PR 2a's fourth
  round) and serve; library add and remove (`config.Edit`),
  init (`saveInitConfig`) and serve's seed (`writeAutoInitConfig`) take
  bridge.yaml's alone, each deciding on what its turn found
  (`FileLock.LoadFound`, `Found`); a restore compares the config with the
  bytes `bridge restore` read before its lock and its prompt, and with what
  its turn found, before its first write, refusing a change, or a name a
  link repointed since (`config.ErrNameMoved`), with nothing restored, and a
  refusal of either at bridge.yaml's own write names what it restored (a
  replaced identity's queue as let go only when the restore removed one)
  and says running it again finishes it; serve and init keep the config's
  name as written (`fsutil.AbsAsWritten`), serve's boot read resolves it
  before each read, reads the file it resolved, and resolves it again after
  (`loadServeConfigFile`, `config.LoadFileAt`), and tells its holder that
  file, or no file where no resolution could follow the name, its console
  then refusing every save until a restart, and init and the seed refuse a
  link to no file before anything is written; a save the turn refuses
  before a rename (`config.ErrChangedInTurn`) writes nothing, the seed then
  saying it wrote nothing and serve loading what appeared, init and bind
  saying the file changed, bind a failed read of its own comparison as that
  read's failure, and a turn whose name now opens another file than it
  locked (`config.ErrNameMoved`, at the lock after its read, at a rename
  after its comparisons, or at a check after its read) writes nothing, every
  CLI writer saying to run it again** (2026-10-24, backlog B506, five
  rounds; the lock itself is config-lifecycle.md's).
  Serve fixes the order: it holds the data dir's
  lock for its whole life (`dataDirHold`) and takes bridge.yaml's for each
  console save, so the data dir's is necessarily the outer one, and bind and
  restore keep it: `bridge output dac bind` takes bridge.yaml's after
  `holdDataDirForMutation` and before its read under the locks, and gives it
  back after its `SaveIf`, before it makes the player's UUID, which is not
  the config; `bridge restore` holds the data dir's for its whole run (the
  prompt included) and `RestoreWithOptions` takes bridge.yaml's, when the
  snapshot holds the file and the caller maps it, before the player's
  reservation and identity and the copies, holding it until it returns, so a
  config another writer holds refuses the restore with nothing restored
  (`TestARestoreRefusedTheLockRestoresNothing`: a track added after the
  snapshot is still there). Since the second round the snapshot's
  bridge.yaml is written in that turn, through `FileLock.SaveBytes`, staged
  where the config's name resolves and renamed in only over the file the
  turn found: `copyFile` staged it in the directory `filepath.Dir` cleaned
  the name to, and renamed it over whatever an edit had put there meanwhile
  (`TestARestoreLeavesAConfigChangedInItsTurn`, red before: the snapshot's
  copy over the edit).

  **A refused restore restores nothing, a late one says what it did, and
  running it again finishes it** (the third round: the Claude review's
  Medium, and Codex's review of the brief). `bridge restore` reads the
  config before it takes the data dir's lock and asks for confirmation,
  and works out every target from that read (its data dir, its TLS pair);
  a library add, an init or an edit can change the config while it asks,
  since bridge.yaml's lock is not held at the prompt, and the second round's
  restore compared only with what its own turn found, after that change, and
  restored into the data dir the config no longer named. Now `restoreCmd`
  hands the restore the bytes it read (`loadCLIConfigFile`,
  `RestoreOptions.ConfigAsRead`), the restore takes bridge.yaml's turn
  whenever it has them (a snapshot without bridge.yaml included), and once it
  has read the snapshot, before its first write (the player's reservation),
  `configStillAsRead` asks whether the turn found exactly those bytes and
  whether the file, read again, is still the one the turn found: a config
  changed since either refuses the restore with nothing restored ("… is not
  the config this restore read when it worked out where each file goes:
  another writer changed it since …, so nothing was restored: run the
  restore again, to restore into what the config names now"). A writer that
  takes no turns can still change the file while the files before
  bridge.yaml are copied; the refusal at bridge.yaml's own write then names
  the files restored before it, the player's identity with its reservation
  among them (and the queue it let go, which until the fourth round it named
  whether or not the restore had let one go: below), and those not
  restored, and says that running the restore again finishes it, putting
  every file the snapshot holds back, bridge.yaml over that change
  (`partialRestoreError`); it said "nothing was written" until then. The copies keep their order. Red before:
  `TestARestoreRefusedBeforeItsFirstWriteRestoresNothing` (an edit landed
  just before the first write: every file before bridge.yaml restored, the
  reservation, the identity and the queue included, each live file holding
  bytes the snapshot's differ from), `TestARestoreRefusesAConfigItsTargetsDidNotComeFrom`
  (the config changed since its caller read it, with a snapshot that carries
  bridge.yaml and one that does not: restored), the late refusal's words in
  `TestARestoreLeavesAConfigChangedInItsTurn` (which then runs the restore
  again and finds every target as the snapshot has it), and in `cmd/bridge`
  `TestARestoreRefusesAConfigChangedWhileItAsked` (its data dir, and its TLS
  pair, changed at the prompt: the database replaced).

  Nothing takes the data dir's lock while it holds bridge.yaml's. The data dir's lock is a try that never waits and
  bridge.yaml's waits at most `config.LockWait`, so no order could block
  forever; the fixed one keeps it so if the data dir's ever waits, and keeps
  a command from holding bridge.yaml's, and every writer behind it, while it
  is refused the data dir. `TestTheDataDirLockComesBeforeTheConfigLock`:
  with bridge.yaml's lock held by another open, bind and restore are found
  holding the data dir once they wait for bridge.yaml's (the lock's own word
  for it, `config.LockWaitedForTest`), and go through once it is free; with
  both held, each is refused at the data dir at once ("already running on
  the data dir"), never after waiting out bridge.yaml's. The check asks the
  data dir's lock once, never in a poll: that lock is a try, so a poll
  holding it at the instant the command asked for it would refuse the
  command. Red on main: bind and restore returned at once, exit 0, never
  waiting. The first round asked halfway through the 5 s wait, a fixed
  sample a slow runner could miss in either direction; the second round's
  control (bind's two locks swapped) went red 10 runs in 10.

  **library add and remove's offline change is one turn of bridge.yaml's
  lock** (`config.Edit`): the config is read again under it, after the
  admin probe that read it first, and every decision is made on that copy,
  already configured or not, the root list `ValidateRoots` checks, the 1→N
  wipe, the last root, the basename guard and the collapse; the library
  index's wipe or prune runs in the turn, and a save that fails after a wipe
  retargets the carry as before (`retargetAbandonedCarry`,
  `RetargetFirstIndexedCarry`), the turn's own refusal just before the
  rename (a writer that takes no turns, landing after the turn's read) among
  those failures. Every message and exit code is as it was;
  a lock another writer holds past the wait is "library add: another bridge
  command or the running bridge is changing …", exit 1.
  `libraryEnv.beforeLock` is the window between the first read and the turn.
  `TestLibraryChangesKeepASettingsSaveThatLandsAfterTheirRead` (a console
  save through a holder in that window is kept, for add and for remove; red
  on main, `libraryName "Test Library"`), and
  `TestBindKeepsALibraryAddThatLandsInItsWindow` (a library add started
  while bind holds the lock, between its read and its save, waits for bind's
  turn and adds its root to the file bind wrote; red on main, bind refused
  by its byte comparison and the binding gone). Since the second round that
  test holds bind's turn until the add is waiting for the lock, which the
  lock says (`config.LockWaitedForTest`), and fails at once if the add
  finishes first; the first round's 300 ms passed whether or not the add had
  reached the lock.

  **init's turn is its final check and save, never the run**
  (`saveInitConfig`): the lock, `configChangedSinceRead` (which reads the
  file again), then `cfg.Save` with the turn. A run asks its questions
  between its read and that turn, so it decides from its read and refuses a
  file that changed, as it did before, rather than hold every other writer
  off while it waits on the operator; no writer that takes the lock can land
  between the check and the save. `TestTheChangedConfigCheckIsTheStepBeforeSave`
  pins it by the syntax tree (initCmd saves once, through `initSave`, the
  save's seam since backlog B989, which calls `initHost.save` or
  `saveInitConfig` and nothing else, production's `initHost.save` being
  `saveInitConfig`, and calls neither the check nor `cfg.Save` itself; in
  `saveInitConfig` the lock
  comes before the check and the check directly before the save), and
  `TestInitRefusesAConfigThatChangedWhileItRan` the refusal. The save then
  compares the file once more just before its rename (the turn's own
  comparison, the second round), and init answers its refusal with the
  check's own words ("the config at … changed while this init ran …; this
  run did not write it", `sayConfigChangedWhileInitRan`), exit 1:
  `TestInitsSaveLeavesAConfigChangedWhileItSaves`, red before, the edit
  written over. Since the third round the check compares the run's first
  read with what the turn found (`FileLock.Found`), the turn's own bytes,
  rather than reading the file once more; init names the config file as
  written (`fsutil.AbsAsWritten` of `--dir`, the file the OS opens for it,
  where `filepath.Abs` cleaned a `..` after a link away), keeps the data dir
  `filepath.Join` of the cleaned directory as before, makes the directory as
  written, and refuses a config that is a link to no file before it writes
  anything (`config.CheckName`): until then it minted its TLS pair, made its
  data dir and saved its config over the link
  (`TestInitRefusesALinkThatLeadsNowhereBeforeItWritesAnything`). A config
  dir that does not exist yet, below a linked ancestor, is made where the OS
  puts it (`TestInitMakesANestedConfigDirUnderALinkedAncestor`).

  **serve --init-if-missing writes its seed only while the config is still
  missing in its turn** (`writeAutoInitConfig`, which answers whether it
  wrote; the boot's "wrote a default" line follows that answer), so a config
  another writer saved after serve looked is kept and loaded.
  `TestTheSeedKeepsAConfigWrittenBeforeItsTurn`. Its save asks once more
  just before the rename (the second round): a config a writer that takes
  no turns put there meanwhile is kept too, the seed answers that it wrote
  nothing, and serve loads that config
  (`TestServesSeedLeavesAConfigThatAppearsWhileItSaves`, red before: the
  seed renamed its default over it and said it wrote). Since the third round
  the seed decides on the turn's own answer (`FileLock.Found`: a turn that
  found no file), not a `Stat` beside it, makes the config's directory as
  written, and a name that is a link to no file is refused by its turn, so
  the seed neither makes the file the link names nor puts one in its place
  (`TestServesSeedRefusesALinkThatLeadsNowhere`, red before: it wrote its
  default over the link). Serve keeps its config's name as written
  (`fsutil.AbsAsWritten`), for its load, its seed, its console's saves and
  its backups: it cleaned the name with `filepath.Abs`, so for
  `cfg/link/../bridge.yaml` it loaded, locked and saved `cfg/bridge.yaml`
  while the OS, and every CLI writer, opened `real/bridge.yaml`
  (`TestServeOpensTheConfigItsNameOpens`, red before: it saved the decoy at
  the cleaned name); the base of the config's relative paths is still the
  one `config.Load` takes from the name, so its data dir does not move.

  **bind answers the turn's refusal as its own** ("changed after bind read
  it, so the binding was not written: run bind again"): the turn's
  comparison, against the file as the turn read it, runs before bind's
  `SaveIf` comparison, against bind's own read in the turn, and the two
  differ only by the instant each read
  (`TestOutputDACBindNeverWritesOverAnUpdateAfterItsRead`). Since the third
  round bind decides on the config its turn found (`FileLock.LoadFound`) and
  its `SaveIf` compares the file with those bytes (`Found`), before each
  attempt at the rename, reading as the turn's comparison reads
  (`config.ReadFile`, asked again while Windows refuses the read for a
  moment), and a read that fails for good is reported as that read's
  failure ("save config: read … again before replacing it: …"), never as a
  config that changed (`TestBindsOwnComparisonAsksAgainWhileTheConfigIsBusy`,
  `TestBindsOwnComparisonSaysAReadFailedForWhatItIs`, red before: "changed
  after bind read it" for both).

  **The fourth round** (the same day) took the reviews of the third; the
  turn's half of it is config-lifecycle.md's, where a turn resolves the
  config's name again once it holds the lock, before each rename attempt
  and at its check, and refuses a name that opens another file than it
  locked (`config.ErrNameMoved`, a `*config.NameMovedError` saying "… now
  opens another file than the one this writer locked …, so nothing was
  written: run it again"). Every CLI writer refuses it with those words and
  none tries again on the file the name opens now: library add, waiting
  for the lock beside the file its name opened while the link at the name
  was repointed to a twin holding the same bytes, wrote that file, wiped the
  library index for its second root and said it had added the root; now it
  refuses with nothing written and the index untouched
  (`TestLibraryAddRefusesANameRepointedWhileItWaited`, red before: exit 0,
  the file written, `bridge.db` made by the wipe). A restore takes a moved
  name as it takes a changed config (`configMovedOn`): before its first
  write a `configChangedError` with nothing restored, at bridge.yaml's own
  write a `partialRestoreError` naming what it restored
  (`TestARestoreRefusesANameRepointedBeforeItsFirstWrite`, red before: every
  file restored and the snapshot's bridge.yaml written into the file the
  name no longer opened; `TestARestoreSaysWhatItRestoredBeforeANameRepointedAtItsConfig`,
  red before: the snapshot's copy written there). The late refusal names a
  replaced identity's queue as let go only when the restore removed one
  (`discardReplacedPlayerQueue` answers whether it did): a restore of the
  identity the box runs keeps its queue, and one over a box with no queue
  removes none, and both said "and its queue let go" (Codex's Low on the
  third round; `TestALateRefusalDoesNotSayAKeptQueueWent` and
  `TestALateRefusalClaimsNoQueueWhereThereWasNone`, red before, each with
  the edit landing just before bridge.yaml's write, after the files before
  it were restored; `TestALateRefusalSaysAReplacedIdentitysQueueWent` the
  guard). Serve's boot read (`loadServeConfigFile`, `config.LoadFileAt`)
  resolves the config's name just before it reads and just after, reads
  again when the two differ, up to three reads, and refuses to start on a
  name that moved across each (`config.ErrNameMoving`, naming the name and
  saying to start again once the link is settled); its holder is told that
  file, resolved at the read (`RecordFile(target, raw)`, which resolves
  nothing itself): until then `RecordFile` resolved the name a thousand
  lines of boot after the read, so a link repointed in between, to a twin
  holding the same bytes, had the holder record a file serve never read,
  and the first console save went into it (the Claude review's Low;
  `TestServeRecordsTheFileItsBootReadOpened`, red before: 200, the twin
  written). `serveOpts.afterConfigRead` is the window between the read and
  the rest of the boot.

  **The fifth round** (the same day) took the reviews of the fourth; the
  turn's half is config-lifecycle.md's, where the name is now resolved after
  every read a decision rests on, last, and the window no turn closes is
  stated once. Through the CLI writers: bind's own comparison in its
  `SaveIf`, during which a link at the config's name was repointed to a
  twin holding the same bytes, let the binding be written into the file the
  name no longer opened, exit 0; now the name is resolved after that
  comparison and bind refuses, saying it now opens another file and to run
  it again (`TestBindRefusesANameRepointedDuringItsOwnComparison`). Library
  add, whose turn's own read the repoint fell inside, wiped the library
  index for its second root before its save refused; now the turn refuses
  before its writer's change (`TestLibraryAddRefusesANameRepointedDuringItsTurnsRead`,
  red before: `bridge.db` made by the wipe). A restore's check, during
  whose read the repoint fell, let every file before bridge.yaml be
  restored; now it refuses with nothing restored
  (`TestARestoreRefusesANameRepointedDuringItsCheck`). Serve's boot read
  reads the file it resolved, never the name again, and a name no
  resolution could follow at any of its three reads boots serve on the last
  read through the name with no file: its console refuses every save before
  its turn, saying the bridge could not resolve the file the name opens
  when it started and to restart once the name resolves, and goes on
  refusing once it does (`TestServeRefusesConsoleSavesWhenItsBootCouldNotResolveTheConfig`,
  red before: 200, and the file written). A `bridge library add` beside
  such a serve hands its change to the console, and is refused the same
  way; a CLI writer that takes its own turn is not.

  **A restore refuses a snapshot config that selects another data dir**
  (2026-12-05, backlog B1167). Bridge restore locked the data dir its config
  selects and installed the snapshot's bridge.yaml whatever dir that file
  selects, so the next start opened, or made, a library there while the
  restored one stayed in the locked dir, and a link to the data dir
  repointed at the prompt took the restore's writes to another dir. The
  data dir's identity is sampled through a handle before its lock and asked
  again after the confirmation (below), and a path that no longer leads
  there then refuses before `RestoreWithOptions` makes anything through it.
  Between the two looks, before the prompt, two locks are taken through the
  path, each where it then leads: main's pathname lock makes `server.lock`
  (0600) there if it is not there and locks it, reading `server.pid` there
  when another process holds it, and the first store hold then makes and
  locks `bridge.db-open.lock` (0644) the same way. A path moved after the
  sample is refused at the second look with both locks taken in the other
  directory if it moved before the first, the store's alone if between the
  two, and neither if after both (at the prompt, say); one moved back before
  the second look passes it, each lock taken where the path led then, both
  in the other directory if it led there for both. One root kept on the data
  dir through completion would close these windows; that is backlog B1178's.
  As its last read, on a worker bounded by its context and its wait, the
  restore looks up the dir the snapshot's bytes select at the live config's
  name in its environment (`config.DataDirIn`, Load's own quiet default and
  override routines), and decides after the config's and the snapshot's
  last checks, before the install marker's record (`lookUpDataDir`): the
  locked dir however spelled (dots, a link, a case alias) restores; another
  dir, or none, refuses with both absolute paths, printed from the error's
  fields (`DataDirMismatchError`), never the restore's respelled words; a
  config that does not say, a moved path, a comparison that cannot be made
  and a lookup past its bound each refuse in words of their own. Restore and
  the next start agree only for one config name and one BRIDGE_DATA_DIR: run
  restore with the value the service starts with, or none where it has
  none, and keep it for that start (`restoreEnvHelp`).
  `TestRestoreEffectiveDataDir` pins it.

  **B1167: two bounded observations beside main's lock** (2026-12-05).
  A root kept open on the data dir, with the lock taken in it (9610ea62),
  was withdrawn: `internal/fsutil` and the lock are main's again. Restore
  runs main's record check and preparation, samples the data dir's
  identity through a handle on a bounded worker (`probeDataDir`,
  `probeBeforeLock`), then takes main's pathname lock (`lockServeDataDir`:
  `fsutil.OpenLockFile`, the try, the contention refusal with the pid
  `recordedServePID` reads, the unlock before the close), with main's
  fallback refusal and both admin probes. The first store hold and the
  journal check precede the prompt, which shows the spelling. After the
  confirmation and the second admin probe another worker asks whether
  that spelling still leads to the sample (`stillAt`, `probeAsked`) before
  `RestoreWithOptions`, whose admission takes the second store hold; the
  captured config's lookup and decision stay as above. A worker hands back
  an identity or an error, closes its handle, holds nothing of the restore
  and makes nothing; its caller waits within the context and its phase's
  own wait (`probeWaits`, 10 s), asks the context as it receives the answer
  and refuses with the phase and the cause, a failed read told from a
  move; the read can outlive the wait. The lock is the path's, not the
  sample's: what the path's operations do between and after the two
  observations, the lock and main's synchronous pid read among them, is
  backlog B1178's, whose first part (*B1178*, at the end of this file)
  replaces the database in the sampled directory alone and compares the
  path with it before the new epoch. The restart agrees only under the
  same config name, directory mapping and `BRIDGE_DATA_DIR`.

  **Don't take the data dir's lock while holding bridge.yaml's, take
  bridge.yaml's across init's prompts or a restore's prompt, decide a
  library change on the read before the turn, restore into targets worked
  out from a config that changed since it was read, or through a name
  repointed since, say nothing was written after a restore wrote files, or
  that a queue went that the restore kept, clean a config's name in an
  entry, resolve serve's config file anywhere but at its boot read, boot a
  holder on a file its boot read was not of, retry a writer on the file a
  moved name opens, write a restored bridge.yaml past its turn, or one that
  selects another data dir (B1167).**

## Player floor and reset (B524 round 5, 2026-10-24)

**The player floor is monotonic across identities; reset keeps it byte-identical. Only `--discard-floor` drops it after BOTH local seals, replacing a damaged seal entry, with a fresh seal synced beside it before the entry moves, only once `player-initialized` holds a durable seal; its one-shot exemption opens after the floor rename and directory sync, and any floor, UUID or queue evidence consumes it before completion returns. A seal entry that is not a regular file is still a seal: completion keeps it unopened and records the seal in `player-initialized` beside it, only discard replaces it, and no advice says to move a seal record aside; a discard stopped at the seals says to run it again. A damaged initialized marker stays present with its exemption spent. Only a start's preflight warns about it, once per serve boot or bind, and only beside a readable, unexhausted floor naming the UUID: move it aside, or keep it when its sealed bit is the only intact seal; never discard that floor. Beside a lost floor nothing warns, and the refusal says not to move it. Player-file errors turn the player off with a reason, never stop serve; seal-repair errors block neither backup nor identity-free restore, only a busy one is deferred, and a failed one's advice names its cause, claiming a recurrence only for a persistent one. Serve boot, start, bind, reset, backup and restore adopt UUID-only upgrades at 2^31 plus a random value below 2^24 on BOTH counters; the bound is counter space, including skipped reservations, never issuance count. Restore adopts first, from its own random source, before taking max(snapshot, live) plus its jump; a snapshot listing no floor and holding none counts as 2^31 + 2^24 from an older writer and is refused from this one, and one holding a floor it does not list is refused as a damaged manifest. Start and backup require a matching UUID/floor; exhausted minting changes neither. Never repair a live floor from a snapshot. Two live boxes, older cross-box snapshots, pre-upgrade counter space reaching 2^31 and loss of both seals remain unsupported.**

Ordinary reset keeps the box's numeric upper bounds across all identities,
including identities displaced by successful or interrupted restores. It needs
no UUID history or pending transaction flag: after a durable queue unlink, an
old UUID can run empty; after the UUID unlink, the checked wrapper mints a new
UUID and restamps by max. Reset reads the floor strictly, with Lstat deciding
absence, and never reads the UUID it removes. A directory at the UUID or queue
path refuses; malformed UUID bytes, inaccessible UUID bytes and dangling UUID
links can be unlinked safely while the floor remains intact. The command keeps
its exclusive lock, refuses the lock fallback, probes admin before and after
confirmation, and lives beside backup and restore, not under output player.

`player-initialized` and `player-floor-discarded.json` are version-1 local
markers with one bounded, nonblocking reader. Existing entries, including
unparsable bytes and non-files, count conservatively as initialized or sealed.
Only a well-formed newer version requires a newer bridge. Ordinary lifecycle
operations preserve their bytes except when completing a lone seal or consuming
a sealed exemption on allocation evidence or the first mint after discard. Discard records `sealed:true` in the initialized
marker as independent evidence, after the seal file is durable and before any
queue, UUID or floor is removed. It replaces an unparsable or non-file marker
with a fresh one, staged and synced beside it before the old entry is renamed
aside (B539), a damaged seal entry only once `player-initialized` holds a
durable seal (round 11). A damaged initialization marker beside a matching floor is kept as evidence;
its start preflight warns to move it aside, or to keep it when its sealed bit is the only intact seal, without discarding the floor (round 10). A missing floor beside a UUID, queue or initialization marker is
loss, except the UUID-only upgrade and the unconsumed post-discard exemption
described below.
A queue without UUID refuses minting, because an unstamped v1 queue must not
appear under a new device. Existing valid floors gain the initialization marker
before a UUID is published. Pristine initialization commits a v2 zero floor,
then marker, then UUID. The UUID writer fsyncs the parent after rename.

`--discard-floor` durably seals every future incoming identity restore, unlinks
queue then UUID with directory barriers after BOTH seals are durable, renames even a non-file floor aside
with a random suffix, then fsyncs the directory. Rerunning completes any
interruption. After the queue and UUID unlinks, the floor rename and its directory sync, discard records
`sealed:true,minted:false` in the initialization marker. This permits one fresh
floor. The next mint durably records `sealed:true,minted:true` after the floor
and before UUID publication. Ordinary reset preserves that consumed state;
losing the floor afterwards refuses start. A retry of an interrupted mint with
a durable floor reestablishes the marker barrier before publishing a UUID. A sealed box still restores ordinary
data from a snapshot copy without UUID and floor; an identity-bearing restore
refuses before restoring data and explains that remedy; completing a lone local
seal and adopting a UUID-only destination may precede snapshot writes. The seal never leaves
through backup. Ordinary reset does not free exhausted counter range.

**A snapshot captures UUID then floor through bounded Windows sharing retry, refuses a captured UUID without a readable floor, and records `playerFloorRequired` in its manifest. Schema stays 2; local initialization and discard markers never travel in backups. Restore refuses that writer's UUID without its listed floor, refuses a floor the snapshot holds but its manifest does not list as a damaged manifest, and bounds an older writer's floorless snapshot at 2^31 + 2^24, completes a lone local seal, checks the seal, adopts a UUID-only destination from restore's own random source (the adoption's draw, then the jump's), then checks the live floor and both exhaustion bounds before restoring any data, then writes max(snapshot, live) plus the jump, ensures the initialization marker, durably clears a replaced identity's queue and writes the UUID through its own durable writer.**

The engine independently refuses unreadable or corrupt reservation data instead
of moving it aside and starting at zero. Queue-corruption recovery is separate.
A non-file is refused without waiting and names moving it aside, rather than
sending the operator to an ordinary reset that also refuses the floor. Restore
preserves the existing max-and-jump and queue ordering, without history hooks.
A listed snapshot floor still must parse and name its captured identity; older
unmarked snapshot compatibility remains subject to the documented migration
margin. The exhausted-destination remedy is a snapshot copy without UUID and
floor, preserving the box's identity, or explicit discard with its permanent
seal. Local files cannot detect full data-directory rollback or erasure.

Tests cover X at 2e9 → restore Y → reset → old X or Y, including an interrupted
UUID commit followed by a refused start, reset and a real engine restart, every discard crash point,
marker barrier failures, initialization order, byte-identical ordinary reset,
seal and lost-floor preflight with no writes, backup without a floor, and both
serve and bind through the shared wrapper. Negative controls and gate outputs
are in the round-five scratch report. The design replaces the history model
after four rounds failed to converge: remembering names was unnecessary while
preserving their shared numeric bound supplies the same-box proof directly.

### Round 6: pairing, recovery and the upgrade boundary

Before any mint write, the floor must leave room for the engine's skipped
4,096-value block and its first value in BOTH counters (`Reservation.Exhausted`,
using `startCounter`). Exhaustion advises discard and leaves the floor byte
identical, with no UUID written. A local seal may be completed or consumed before that preflight; a UUID-only
restore destination is adopted before its live-bound check. Restore's stricter bound additionally
reserves its largest jump and 2^24 values of running room.

A current UUID is a regular directory entry by Lstat, never a symlink, and the
floor must name exactly it. A successful mint restamps the floor before writing
the UUID; restore likewise writes its named floor before UUID. An interrupted
restore can leave mismatched names: start and backup refuse, and ordinary reset
keeps both numeric bounds while allowing the next mint to restamp them. A live
version-1 reservation has no UUID and cannot establish this pairing: ordinary
reset retains its counters and the next mint writes version 2. Historical
version-1 snapshot floors remain accepted as migration inputs; restore names
the new live floor before publishing that snapshot's identity.

Backup captures UUID first, then reads the floor through the bounded sharing
retry and requires the same name. A concurrent discard and mint cannot publish
an old UUID with the new identity's zero floor. A missing floor names discard
and its seal consequence while Lstat still finds the UUID; only a UUID that
vanished between captures receives retry advice. Restore's floor-loss error
also explains the snapshot-copy remedy and discard's permanent consequence.

A UUID-only upgrade is a valid regular UUID with no floor, queue, initialization
marker or seal. Serve boot, start, bind, reset, backup and restore adopt it without sealing.
Start, bind and backup retain the UUID; reset adopts its floor before removing
the UUID. Both counters start at 2^31 plus a random value below 2^24, followed
by the durable initialization marker. A UUID-only restore destination has an
unknown history, so restore adopts it first, then takes the larger of that
new floor and the snapshot bound before adding its smaller jump. Serve performs this adoption under server.lock before TLS
and live backups, even when playback is disabled, without minting on a pristine
box. Backup takes that lock for adoption and rechecks the captured UUID;
if adoption is busy, stop the service and run the backup again. It also takes
the lock for seal completion: a busy completion is logged and left to the next
lifecycle operation, and any other failure is logged with its error and the
advice to restore write access, since it recurs at the next serve boot or
start (round 10); backup still checks the captured pair.
A main-era engine can hand out token 4097 without saving a queue, so losing ONLY
its floor looks identical. The adoption bound is pre-upgrade counter space below
2^31, including skipped reservations; a count of values handed out cannot bound
that space. Reaching the upper half before floor loss remains unsupported.
Additional lifecycle evidence makes an absent floor a loss, except immediately
after a completed explicit discard and before its first mint.

### Round 7: one-shot exemption and completing a lone seal

A seal file without the initialized marker's seal bit is completed by the next
lifecycle operation, after verifying the first record's durability. Start, reset,
restore and serve boot hold the lifecycle lock; backup takes it for this repair,
so it cannot overwrite a concurrently minted bit. Completion preserves a consumed
bit and marks it consumed when UUID, queue or floor evidence already exists.
Malformed initialized records beside a valid seal stay untouched for conservative
floor-loss checks; completion verifies the seal and returns. With a readable
floor naming the UUID they start, with a warning to move the marker aside.
Their exemption is spent; later floor loss still refuses. Newer records are never rewritten. Restore may complete the local seal before refusing an
identity import, but writes no snapshot data. Ordinary floor and exhaustion
refusals without an incomplete seal remain free of writes.

The real-engine regression starts from main's initial zero reservation without
markers, reads token 4097 without creating a queue, stops, deletes only the floor,
adopts, and starts again above the jumped floor. Another runs discard, mint,
engine allocation, ordinary reset and floor-only loss: the next start refuses.
Barrier regressions pin floor → consumed marker → UUID and the first seal's
barrier before the second record. The disabled-player boot and live-backup tests
cover the upgrade while server.lock is held.

The discard evidence is duplicated in the seal and initialized marker rather
than added to reservation JSON. Every floor writer, including the engine,
leaves these independent files untouched. After both seals are established, losing, truncating or replacing any
ONE file cannot reopen identity imports, before a fresh start or after engine
reservation writes. The smallest deletion set that CAN reopen imports is both
`player-floor-discarded.json` and `player-initialized`, after a fresh identity has
a readable floor (or immediately after discard before a new identity exists).
This two-file loss, full storage rollback, two live holders of one UUID, and
non-latest cross-box snapshots are documented limits, not guaranteed recovery.
The new single-file-loss matrix, second-seal barrier test and recovery tests
pin the supported boundary. Both markers remain local and excluded from backup.


### Round 8: counter-space bound and player-only failures

A main-era start skips a 4,096-value block and reserves the next block, even
without edits or a saved queue. After 4,097 starts it has published only 4,097
tokens, yet the highest is 33,558,529 (8192 × 4096 + 4097). The old adoption
jump from zero could fall below those values for every draw. Adoption now
sets BOTH counters to 2^31 + r, with 0 <= r < 2^24. It covers pre-upgrade
counter space strictly below 2^31, including skipped and reserved values;
it cannot establish an absent floor's actual history. At the largest draw,
2,130,706,432 values remain before uint32 exhaustion, comfortably past the
engine's required 4,096 skipped values plus its first value. Restore still
uses max(snapshot, live) + 2^24 + r, after adopting a UUID-only destination
as described in round 9; such a destination has no known bound beforehand.
`TestAdoptionBoundsReservedSpaceAcross4097Restarts` runs the real engine for
every start, deletes only the floor, adopts, and checks both first values.

Completion consumes a valid sealed marker lacking minted whenever ANY floor,
UUID or queue entry exists, even if the other seal file was lost. It does so
before returning, including reset and backup; backup locks before mutating.
This covers old discard markers whose writers never recorded minted. A fresh
discard with no evidence keeps its one-shot exemption. Explicit discard writes
sealed:true,minted:false only after queue and UUID unlink barriers, the floor
rename and its directory sync; a crash before that write is conservative.
`TestDiscardExemptionWaitsForFloorRenameBarrier` pins this final barrier.

A present invalid initialization marker beside a valid seal is not a lone
seal. Completion verifies the first seal's barrier and leaves the damaged
marker untouched. With a matching readable floor, start accepts it and warns
to move it aside; a later floor loss refuses. Serve records other adoption,
completion or preflight errors as a player-off plan and keeps booting, even
with playback disabled. Backup logs a failed local repair and still applies
its strict UUID/floor capture checks. Restore retains a completion error only
for an identity import, so an identity-free snapshot still restores ordinary
data. Neither path copies local markers. `TestDamagedSealedMarkerKeepsBackupAndIdentityFreeRestore`,
`TestSealedExemptionConsumedByEveryEvidenceAndLifecycle`,
`TestCompletionErrorDoesNotBlockBackupOrIdentityFreeRestore`,
`TestPlayerFileErrorsDoNotStopServeBeforeTLS` and
`TestServeKeepsLibraryWithDamagedSealedPlayerMarker` pin these boundaries.


### Round 9: restore adopts before its jump; damaged markers preserve service

A UUID-only destination may have run a main-era engine whose sole floor was lost.
Restore calls the shared adoption path under its existing exclusive lock before
reading the live bound. Adoption writes both counters at 2^31 + r, then the
initialization marker, with the same durability order as start. Only then does
restore add 2^24 + r to max(snapshot, adopted live). The regression runs 8,193
real engine starts without markers or queue edits, captures the first 8,192
reservation, deletes only the floor, and restores before upgraded service boot.
Both first values exceed every token published before restore.

A damaged initialized marker beside a floor naming the current UUID is accepted
by every lifecycle operation. It stays present and grants no missing-floor
exemption. The warning names player-initialized and advises moving it aside;
start re-ensures it, and completion beside a valid seal records sealed and minted.
A later floor loss refuses. Missing or unreadable floors retain discard advice.
Backup's busy-stop-and-retry advice applies to adoption alone; busy or failed seal
completion is logged and left to the next lifecycle operation (round 10 below: only
a busy completion is deferred).

### Round 10: floorless snapshots, restore's draws, busy completion and one warning

A snapshot whose manifest lists no floor beside its player UUID (the unmarked
case of `snapshotReservationFloor`) cannot bound what that identity handed out.
This bridge never writes one with a readable UUID: backup refuses a missing
floor unless the box is in the UUID-only state, which it adopts first and then
captures, and every manifest it writes records `playerFloorRequired`. Restore
refuses such a snapshot of this bridge's making, whose floor was stripped, with
the snapshot-copy remedy before any write. One from an older writer, whose
manifest has no such record (`bridgeVersion` is the build's stamped version and
cannot tell the two apart), takes the adoption ceiling, 2^31 + 2^24, as its
bound. One helper, `floorlessSnapshotBound`, applies both, right after
`snapshotReservationFloor` and only when nothing is listed; `marked` stays
false, so the missing-mark warning still fires, and a listed floor that is
missing or corrupt keeps its refusal. Restore then writes max(ceiling, live)
+ 2^24 + r. The 2^24 term covers a source that upgraded and adopted after its
snapshot: adopted at the largest draw and started once, its durable floor is
2,164,273,151 (2^31 + 2^24 + 12,287, as measured), below the restored
2^31 + 2^25. Codex's 8,193-start main-era
sequence now restores at exactly 2^31 + 2^25 with draw zero and
2^31 + 2^25 + 2^24 - 1 with the largest; it restored at 2^24 before.

Restore adopts a UUID-only destination with its own random source
(`RestoreOptions.Random`, crypto/rand unless a test injects one), the
adoption's three bytes before the jump's: six there, three elsewhere. Every
other adopter keeps crypto/rand. The adoption draws before it writes, so a
source that fails at once leaves the UUID-only state untouched; one that
fails after the adoption's draw leaves the adopted floor durable and no
snapshot data, and a retry jumps from that floor.

Only a busy server.lock defers a backup's seal completion, which backup logs as
deferred to the next lifecycle operation. Any other failure, such as a data
directory backup cannot write, recurs at the next serve boot or start: backup
logs it as a failure, with its error and the advice to restore write access to
the data directory, or a marker refusal's own remedy. Busy adoption still
refuses the backup and says to stop the service and run it again.

Marker reads log nothing. `CheckPlayerStart` is the one place that warns, once
per call: serve boot's preflight, once per boot, covering the player that boot
starts, and bind's. The minter and every other lifecycle operation preflight
silently, and no process state hides a later boot's warning. The move-aside
warning needs a readable floor that names the current UUID and is not
exhausted, beside a present, invalid marker. When that marker reads
`sealed:true` and no valid `player-floor-discarded.json` exists, its sealed bit
is the only intact seal: moved aside, the next start would write an unsealed
marker and reopen identity restores, so the warning names the seal and says to
keep it. The player runs as it is; `bridge reset-player --discard-floor`
rewrites both records at the cost of the identity and its queue. Beside a lost
floor nothing warns, and every floor-loss refusal with the marker present says
`do not move player-initialized aside`.

`TestThisBridgeNeverCapturesAFloorlessIdentity`, `TestThisBridgesSnapshotWithoutItsFloorIsRefused`,
`TestLegacyFloorlessSnapshotRestoresAboveTheAdoptionCeiling`, `TestLegacyCeilingCoversASourceThatAdoptedAfterItsSnapshot`,
`TestLegacyCeilingYieldsToEachHigherLiveBound`, `TestLegacyFloorlessSnapshotOntoAUUIDOnlyBox`,
`TestALegacySnapshotsListedFloorStillMustRead`, `TestRestoreAdoptsWithItsOwnRandomnessFirst`,
`TestRestoreAdoptionDrawFailureWritesNothing`, `TestRestoreAdoptionDrawThenFailureKeepsTheAdoptedFloor`,
`TestBusySealCompletionIsLeftToTheNextLifecycleOperation`, `TestFailedSealCompletionKeepsItsErrorAndNamesWriteAccess`,
`TestBusyAdoptionStillAsksToStopTheService`, `TestFloorLossRefusalsNeverAdviseMovingTheMarker`,
`TestMoveAsideWarningOncePerStart`, `TestMoveAsideAdviceNeedsTheFloorToNameTheUUID`,
`TestADamagedMarkerHoldingTheOnlySealIsKept`, `TestServeBootRefusesALostFloorWithoutTheMoveAsideWarning`,
`TestServeWarnsOnceEachBootBesideADamagedMarker` and `TestBindWarnsOnceBesideADamagedMarker` pin these boundaries.

### Round 11: an unlisted floor, a non-file seal and completion advice by cause

Every writer that captures the floor lists it beside the UUID, those from
before the `playerFloorRequired` record included (main since 5a0, and round
9's), so a snapshot that holds `player-ids.json` and does not list it has a
damaged file list. On round 10's code one bad byte in that entry
(`player-ids.json` read as `player-ids.jsoo`) sent such a snapshot down the
older writer's path, and its intact floor gave way to the adoption ceiling.
Codex's sequence, run through `bridge restore`: a box adopted at 2^31 starts
4,097 times, is captured by such a writer, has that entry corrupted and is
restored onto a pristine box at draw zero; the floor came out at
2,181,038,080, and the restored player's first startup token, 2,181,042,177,
was the source's last. When the manifest does not list the floor, restore now
Lstats `<snapshot>/player-ids.json`, never opening or following it
(`unlistedFloorError`). An entry of any kind refuses before anything
snapshot-derived is written, the adoption included, with the snapshot-copy
remedy or a newer snapshot of this box, never just another one. Only
ErrNotExist is a genuine absence, which `floorlessSnapshotBound` then treats
as round 10 does; any other Lstat error refuses with itself. Restore's own seal
completion still runs first: it adds local seal evidence only.

The manifest's word for a file's absence is taken in three other places, none
of which can weaken the floor. An unlisted `player-uuid` makes the restore
identity-free: the box keeps its own identity and floor byte for byte, and no
identity the snapshot held comes back. An unlisted console account, library,
token store, TLS pair, config or harvest file is not restored and holds no
part of the floor. Listing, pruning and the restore preflight read manifests
for display, retention and schema only.

A seal entry that is not a regular file, a directory, a symbolic link or a
named pipe, is still a seal, as `playerRestoresSealed` already counted it.
`ensurePlayerMarker` refused one with "is not a regular file: move it aside",
which start, a backup's completion and every adoption printed, and following
that advice dropped the box's only seal record. It now keeps such an entry
under either marker's name, never opening or following it (a sibling's
barrier), so completion goes on to record the seal in `player-initialized`
beside it: twice recorded. Only discard replaces it. Beside such an entry a
damaged marker reading `sealed:true` gets the move-aside advice, since start
seals the marker again there; beside a missing seal file, or one whose bytes do
not read, the advice still says to keep the marker. Round 10's reason, that
the next start would write an unsealed marker, holds beside a missing seal
file; beside one whose bytes do not read, start seals the marker again too, and
the advice keeps the intact record either way. No move-aside or remove text in
`internal/backup` or `cmd/bridge` can now be printed for
`player-floor-discarded.json`, or for `player-initialized` holding the only
seal: the move-aside warning is given only where the marker is not the only
seal record, and the other texts concern `player-uuid`, `player-queue.json`,
`player-ids.json` or a copy of a snapshot.

Discard repaired a damaged seal entry by renaming it aside and then writing a
fresh one (since B539 the fresh one is written first), and it repaired the
seal file first: with `player-initialized` gone, a crash between that rename
and the replacement left no seal record. With the seal entry damaged, discard
now seals `player-initialized` first, so each record is renamed aside only
while the other holds a durable seal.

A failed seal completion's advice names its cause and claims no more than it
supports. Each step tags its error where it happens with what it was reading or
writing and the access that needed (`accessError`): an Lstat and a barrier
need the data directory, a marker's read needs that file, a marker's write
needs write access to the data directory, and opening server.lock needs that
file. A permission error names that path and access, and says serve boot and
start fail on it too when run as this user, since a CLI backup need not run as
serve does; a read-only data directory says so; a marker refusal keeps its own
remedy; any other error, an interrupted or refused lock or an I/O error, keeps
only its error. `fsutil.TryLock` maps flock's EWOULDBLOCK, the same Errno as
EAGAIN on every unix it builds for, and Windows' `ERROR_LOCK_VIOLATION` to
`ErrLocked`, nothing else, and retries EINTR inside; the mapping is a pure
function now, `lockedErr`, pinned per platform.

Round 7's test that required a non-regular lone seal to refuse startup is
replaced: `TestANonFileLoneSealIsCompletedAroundIt` completes the seal around
it, spent on a box minted before and open as the one-shot exemption on a box
with no allocation evidence. Three older tests that made their completion
error from a directory seal now use one a newer bridge wrote, and restore's
own completion may write `player-initialized` beside a dangling seal before
its refusal. `TestRestoreRefusesAFloorItsManifestDoesNotList`,
`TestRestoreRefusesAnUnlistedFloorEntryWithoutFollowingIt`,
`TestAnUnlistedFloorTheSnapshotDoesNotHoldIsStillAbsent`,
`TestADamagedManifestRefusesBeforeAdoptingTheDestination`,
`TestARefusedDamagedManifestOnlyCompletesTheLocalSeal`,
`TestRestoreKeepsTheBoxIdentityWhenItsUUIDEntryIsDamaged`,
`TestAnUnlistedFloorRefusesUnlessItIsGenuinelyAbsent`,
`TestANonFileSealIsKeptAndRecordedTwice`, `TestANonFileSealIsCompletedByABackup`,
`TestAFIFOSealIsKeptWithoutOpeningIt`, `TestMoveAsideAdviceCountsANonFileSealAsASeal`,
`TestDiscardRecordsASecondSealBeforeRenamingADamagedOne`,
`TestDiscardFloorRepairsANonFileSealFromTheStateItself`,
`TestSealCompletionAdviceClaimsNothingForATransientError`,
`TestSealCompletionAdviceNamesTheReadItLacked`,
`TestBusySealCompletionAcrossProcesses` and `TestLockedErrMapsOnlyAHeldLock`
pin these boundaries.

### Round 12: one remedy for a directory failure, a file's own access for a file

Round 11's advice named the access a step needed, and three kinds of failure
named one the user already had. An Lstat, which needs the directory's search
access, said read; the marker write's directory sync, in a directory the user
may write and search but not read, said write; and the lock file's open, for
reading and writing, said write access to `server.lock`, also where the file
was missing and the open had failed creating it. A remedy is advice the
operator follows, not a diagnosis, so every failure at the data directory
itself now takes one remedy that always suffices (`directoryAccess`): on unix,
restore read, write and search (execute) access to the data directory and each
directory above it, or clear an immutable flag or ACL on it; on Windows,
restore full control of the data directory. These failures are an entry's
Lstat (in `markerEntry`, `playerEntryNotAFile`, `playerAllocationEvidence` and
the lock file's check), the barrier, which opens the directory to sync it and
creates nothing, and a durable write's temporary file, rename and directory
sync. `ensurePlayerMarker` now takes the entry's kind from the one Lstat that
read the marker (`markerEntry`), so it has no Lstat of its own.

A file's own open names the file (`fileAccess`). A marker's open or read
needs read access to it; an EPERM rather than an EACCES adds "or clear an
immutable flag or ACL on it", which read access alone does not undo. The lock
file is opened for reading and writing and created when missing, so a
permission failure there is told apart by an Lstat through the data
directory's root, which follows nothing outside it (`lockFileAccess`). A
regular file needs read and write access to it, with the same EPERM addition.
No entry, a link the root resolves to nothing, a root that will not open and
an Lstat that fails take the directory remedy: the open failed creating the
file, or never reached it. Any other entry keeps the lock file's write remedy.
The claim that serve boot and start fail on it too holds when they run as this
user, as before.

On the owner's Mac a backup's own lock open needs to read the data directory
(`os.OpenRoot`), so in a 0300 directory it fails there, with the directory
remedy, before completion reaches the seal's barrier; the barrier case drives
the completion itself. The identity-free restore of a snapshot whose
`player-uuid` entry is damaged is now pinned to its one outcome: it completes,
and the box's identity and floor stay byte for byte. Round 10's failed-write
case now asserts the directory remedy.
`TestALockFileThisUserCannotReadNamesReadAndWriteAccess`,
`TestALockFileTheOpenCouldNotCreateNamesTheDirectory`,
`TestAnUnreadableDataDirectoryFailsAtTheSealBarrier`,
`TestAnUnreadableDataDirectoryFailsAtTheMarkerWrite`,
`TestADataDirectoryThisUserCannotSearchFailsAtTheFirstLstat`,
`TestEveryDirectoryStepNamesTheDirectory`,
`TestAMarkerOpenRefusedAsNotPermittedNamesTheFlag`,
`TestAnImmutableLockFileNamesTheFlag`, `TestAnyOtherLockEntryKeepsItsAdvice`,
`TestTheDirectoryRemedyPerPlatform` and
`TestRestoreKeepsTheBoxIdentityWhenItsUUIDEntryIsDamaged` pin these
boundaries.

### Round 13: Windows, one union for a named entry, and busy only for a held lock

PR #1346's first CI run, at 032934fe, was B524's first on Windows, and eleven
cases failed there; nomos, a Windows 11 host on Go 1.27.3, failed the same
eleven at 9a21f8d2. None was a fault of what Windows production does.

- Four tests, seven of the eleven with their subtests, built a fixture with
  the durable writer, which Windows production refuses: the player's minter
  writes its floor durably (`engine.WriteReservation`) and its identity writer
  (`config.WritePlayerUUIDFile`) ends in a directory probe, and with no
  directory barrier both return `atomicwrite.ErrNoDirectoryBarrier`.
  `TestARestoreRefusesAPlayerUUIDThatIsNotOneUUIDAndSaysWhatToDo` seeds its
  identities with plain writes on Windows, and
  `TestSnapshotRefusesAReservationStillHeldOrCancelled` seeds its UUID with
  one, since a backup reads the identity there all the same; the historical
  restores keep the writer of 71af3f26, which returned once its rename landed.
  What each asserts is unchanged, and Windows proceeds where they assert it: a
  player-uuid that is not one UUID is refused before any write
  (`snapshotPlayerUUID`), an identity-free restore writes no player state, and
  a backup's floor read retries a held file.
- `TestAnUnlistedFloorRefusesUnlessItIsGenuinelyAbsent` used ENOTDIR as an
  Lstat error that says neither absent nor present. On Windows
  `syscall.ENOTDIR` is ERROR_PATH_NOT_FOUND, which reads as no entry; it uses
  ERROR_SHARING_VIOLATION there.
- `TestBackupNeverPairsAcrossDiscard` and `TestBackupRetryOnlyWhenUUIDVanished`
  changed the live identity from the snapshot copy's rename, while the copy
  still held the live player-uuid open without delete sharing. Windows
  refused the removal, the hook returned that error, and the rename's retry
  ran again on a temporary file the first attempt had already renamed: "cannot
  find the file specified". The change now runs from a seam
  (`afterIdentityCopy`) once the copy has closed its source, exactly once, and
  the pairing assertions stand. Production retries a rename after its
  temporary file was consumed only where a rename lands and still reports
  failure, as a network share whose reply is lost could; that is not changed
  here.

A permission failure of a step that names an entry, a marker's read or durable
write or the open or lock of `server.lock`, now takes one union rather than a
classification by entry (`entryAccess`, `entryRemedy`). Round 12's
classification still missed an immutable or append-only flag on the marker a
rename replaces, a link chain to a file that refuses reading, a dangling link
into a directory that refuses writing, and a Windows ACL that denies reading
the lock file. On unix the union is the access the step needed on the entry
(read for a marker's read, read and write for `server.lock`), the directory's
remedy, any immutable or append-only flag or ACL on the entry and on what it
links to cleared or a link at it replaced with a regular file, and in a sticky
directory the entry owned or the sticky bit cleared. On Windows it is full
control of the data directory and of the entry, its read-only attribute
cleared or a link at it replaced with a regular file, and any program holding
it open closed. A failure at the data directory alone, an Lstat or the
barrier, keeps the directory's remedy, which now says immutable or append-only
flag. The lock file's per-entry classification and the EPERM branch are gone.
A `server.lock` that is a link leading out of the data directory is no
permission failure: the data directory's root refuses it unfollowed
(`path escapes from parent`), and a seal completion logs it, or an adoption
refuses the backup with it, with that error alone, as in round 12; round 12's
review had taken it for followed.

A backup's adoption takes `server.lock` through the seal completion's open and
lock seam (`openSealLock`, `tryLock`), and only a lock another open holds
(`fsutil.ErrLocked`) makes it busy, with its advice to stop the service; any
other failure to open or take the lock refuses the backup with its own error,
and the lock file's union for a permission error (`adoptionFailed`). The seal
completion's lock refused for permission carries the same union.

On nomos the SSH session holds an administrator's token with SeBackupPrivilege
and SeRestorePrivilege enabled, and Go opens a file with
FILE_FLAG_BACKUP_SEMANTICS, which then reads through any deny entry: the
deny-read case drops both privileges for its duration.
`TestOnlyAHeldLockMakesAdoptionBusy`,
`TestALockRefusedForPermissionNamesTheLockFile`,
`TestTheEntryRemedyPerPlatform`,
`TestALockFileLinkNamesTheEntryAndWhatItLinksTo`,
`TestAProtectedMarkerNamesTheMarker`,
`TestALockFileLinkLeadingOutIsNeverFollowed` and
`TestALockFileDeniedReadingNamesTheEntry` pin these boundaries, beside round
12's permission cases, which now assert the union.

### Round 14: a TMPDIR on tmpfs, and no identity left by a refused start

PR #1346's CI run on Ubuntu 26.04, where `/tmp` is tmpfs, failed
`TestARestoredIdentityHandsOutValuesPastItsSnapshot` at its seed write.
Round 5 made `config.WritePlayerUUIDFile` end with `atomicwrite.ProbeDurable`,
which refuses a root on storage that does not outlive a reboot
(`atomicwrite.ErrVolatile`), and the write came before the test's skip.

On any host, a test-only `init` that makes the medium check answer volatile
for a whole test binary stands in for that TMPDIR. Run that way at 51d2900b,
`cmd/bridge` failed 35 tests and `internal/player/openhome` one; main at
9e7b2675 failed 27 in `cmd/bridge` and none in openhome, where the test
skipped. Nine discovery and OpenHome serve tests that wait for a player that
cannot start were left out of both runs; with a short deadline they fail alike
on both. Twelve tests are B524's to fix: ten failed on B524 alone, and two
more failed on both but, on B524, at their own identity write. Each writes the
player's identity, floor or marker in its temporary directory, through a
fixture or the bind, serve start or restore it drives, and B524's writers
refuse that storage. Each now answers the medium check as a disk does while it
runs (`persistentMedium` in `cmd/bridge`, the seam inline in openhome). The
other 24 fail on main too: they need the engine running, and the engine
refuses volatile storage there as well. A TMPDIR on disk (the workflow's
PR #1349) is their fix, not this round's.

`TestARestoredIdentityHandsOutValuesPastItsSnapshot` had in fact been skipping
on every host since it reached B524 with main's merge at 032934fe. It seeded a
bare `player-uuid`, and since round 5 the engine refuses an identity whose
floor is missing ("player floor is missing"). It now mints its source as
serve's start does (`backup.EnsurePlayerUUID`: the floor, the marker, then the
UUID). It fails, rather than skips, on any refusal except storage the engine
cannot keep IDs on (`ErrBarrierFailed`, `ErrMountsUnknown`,
`ErrMediumUnknown`).

In production, a refused probe leaves no identity behind.
`config.WritePlayerUUIDFile` does rename the file into place before it probes.
But serve's start and bind mint through `backup.EnsurePlayerUUID`, which
writes the floor and the marker through the strict writer first, and that
writer refuses volatile storage before it creates anything; the UUID comes
last. A start on an identity that is already there probes it at its marker
(`ensurePlayerMarker`), and the engine probes again as it starts.
`config.EnsurePlayerUUID` does leave its file when its probe refuses, and a
second call returns it unprobed, but nothing in production calls it.
`TestAMintRefusedForVolatileStorageLeavesNoIdentity` and
`TestServeOnVolatileStorageRefusesEveryStartAndKeepsNoIdentity` pin this.

### B539: a fresh seal synced before a damaged one moves (2026-10-28)

B539 came from round 10: a sealed, minted box loses `player-initialized`, its
seal file becomes an entry that is not a regular file, serve refused with
"player-floor-discarded.json is not a regular file: move it aside", and
following that let the next start write `{"version":1}` and an identity
restore succeed. Round 11 had removed that refusal, so on main at 2c7be326
that sequence ends sealed. What still ended unsealed after a discard was the
discard's own replacement of a damaged record: `sealPlayerMarker` renamed the
entry aside and only then wrote the fresh record, so a failure of that write,
or a crash during it, left the seal's name empty, and the discard said nothing
but the error. Round 11's order kept `player-initialized` sealed meanwhile,
but the next start spent it, and once it was lost too the start after wrote
`{"version":1}` and an identity restore was accepted.

`sealPlayerMarker` now replaces every damaged record through
`atomicwrite.ReplaceDurable`: after every refusal the strict writer makes, the
fresh record is staged beside the entry and fsynced; then the entry is renamed
aside to a unique name and the staged file into its place, with no write and
no sync between those two renames; a refused second rename puts the entry back
and syncs the directory again, and one that cannot says where the entry is
kept; once both renames have landed the chain is synced. No failure of a
single step leaves the name empty. Between the two renames it is empty, since
no rename puts a file in a directory's place in one step, and round 11's order
has made the other record's seal durable before then; losing that record as
well is the loss of both seals, which stays unsupported. A discard that stops
at its seal records says it discarded nothing and to run it again once the
cause is fixed; a record a newer bridge wrote keeps its own remedy.

Refusing a non-regular seal at start, with `--discard-floor` as its advice,
was considered and not taken: round 11 keeps it as a seal at every check, and
a refusal would turn the player off on a sealed box, its only remedy giving up
the player's identity and queue.

`TestTheSealWalkEndsSealedFollowingTheBridgesOwnAdvice` walks B539's four
steps through `bridge reset-player`, serve's boot and `bridge restore`,
following every piece of advice the bridge gives about the seal; with round
10's refusal put back it fails as B539 described.
`TestAFailedHealKeepsTheSealEntryThroughTheNextStarts`,
`TestEveryCrashPointOfTheSealsHealLeavesTheBoxSealed`,
`TestAFailedStepOfTheSealsHealKeepsTheEntryItFound` and
`TestANonRegularSealIsASealAtEveryCheckUntilDiscardHealsIt` pin the rest, and
the `ReplaceDurable` tests in `internal/atomicwrite/replace_test.go` its
contract. `TestDiscardRecordsASecondSealBeforeRenamingADamagedOne` refuses
every rename into the seal's name, so it now drives the double failure, and
passes unchanged.

## B603 — bridge doctor's player-storage line (2026-10-30)

- **`bridge doctor`'s `player-storage` line is the strict writer's own medium verdict on the data dir (`atomicwrite.InspectMedium`), one source for the CLI and the console's doctor (`doctorPlayerStorage` in `buildDoctorDepsFor`), placed just before the output checklist; a data dir that is there and is no directory, a regular file, a link to one or a link to nothing (`atomicwrite.ErrRootNotADirectory`, never `fs.ErrNotExist`), and one below a link to nothing, a regular file or a link to one, is a fail saying bridge serve will not start, which serve refuses since B606, judged by the data-dir line's walk in its words (`dataDirOnItsWay`)** (2026-10-30, backlog B603; round 2, 2026-10-31; B606, 2026-11-02; B659, 2026-11-02). **Don't give the line a medium check of its own, word a good medium as the player starting (serve's other gates still run), show a line for a player the config leaves off, call a data dir "not there yet" where the nearest entry of its path that is there is no directory (serve's MkdirAll stops at it), take a data dir that is no directory for storage, judge the path's shapes by another walk than the data-dir line's, or let an inspection or walk error that names no entry in the way read as ok, or as a fail.**

The orchestrator's amendment 8 to B603: one shared verdict for the writer and
the doctor, its outcomes defined for a disabled player, an absent data
directory and an unsupported platform, and a good medium never read as "the
player will start". `playerStorageCheck` builds the line from the loaded
config and the platform. A player the config leaves off (`output.player.enabled`
not true, the block read) has no line, on Linux or off it. Off Linux a player
the config asks for is "not checked: the bridge's own player runs on Linux
alone", ok, and nothing is inspected. On Linux a player the config's own
refusal turns off is not checked, a warn naming `PlayerEnabled`'s reason, which
names no value (B505). Then `atomicwrite.InspectMedium(cfg.DataDir)`, the
inspection whose verdict the player's strict writer reads as it starts.

An `fs.ErrNotExist` sends the line up the data directory's path
(`dataDirNotThere`; round 2, CodeRabbit on #1368). The inspection resolves
every link in the path, so a link to nothing answers ENOENT as a directory not
made yet does, while serve's `MkdirAll` stops at such a link with EEXIST, as
this user and as root, whose walk is fsutil's own (`mkdirAllAsRoot`)
(`TestServeCannotMakeADataDirectoryThroughALinkToNothing` measures both) and
serve then went on without its lock and started no player (since B606 it
refuses to start); until round 2 every
ENOENT read ok, "serve makes it". From the data directory up, the nearest entry
of its path that is there (`os.Lstat`, the kernel resolving the entries above
it) is judged: a symbolic link there whose `os.Stat` answers ENOENT is a fail,
"bridge serve will not start: <the link> is a symbolic link to nothing, and
serve cannot make <dataDir> through it" ("the player will not start: …"
until B606), hint "point the link at a directory, or set
dataDir in bridge.yaml to one", naming the entry of the data directory's own
path (the head of a chain that ends in nothing) and finding a broken link
reached through a live one where it sits; anything else there (a directory, a
live link to one) is "not checked: the data directory … does not exist yet",
ok, since serve's preparation (`prepareServeDataDir`) makes the components
below it. Every other error,
of the inspection or of the walk, is not checked, a warn, never ok
(`dataDirNotChecked`), its summary naming the data directory beside the error,
since `filepath.EvalSymlinks` answers an entry on the way that is no directory
with a bare ENOTDIR that names none: a permission error advises the service's
user, who may read what this user cannot; any other (a link cycle, which
EvalSymlinks answers as too many links, or a non-directory on the way) advises
mending what the error names on the way, or setting dataDir to a directory
serve can make or use. (A non-directory on the way is no longer one of these
since B659: the walk finds it and fails it, the paragraph on B659 below.)
This said until B606 that serve itself was unchanged,
going on after a lock error that is not contention, and that telling "cannot
make the data directory" from "cannot lock it" there was a follow-up: that
was B606, and serve now refuses a data directory it cannot prepare (the B606
bullet under The CLI and the serve wiring).

*B606 (2026-11-02): a data directory that is there and is no directory.* The
inspection checked the type of no root: a data directory that is a regular
file, or a link to one, resolved, and the mount it lies on was inspected as a
directory's would be, so the line read ok ("… is on storage in which the check
finds no volatile layer"), and a data directory that is a link to nothing
answered EvalSymlinks's ENOENT, the absence of a data directory not made yet,
which the walk above then caught. `InspectMedium` now checks the resolved
root's type before it reads the mount, as the strict writer's `checkPath`
does, and refuses a root that is there and is no directory with a
`*atomicwrite.RootNotADirectoryError` (matching `ErrRootNotADirectory`, and
never `fs.ErrNotExist`): a regular file or any other entry but a directory
(`Kind`, `fsutil.EntryKind`'s), a link that leads to one (`Link`, `Target`),
and a link at the root whose links lead to nothing (the root's own entry a
link, its resolution ENOENT). The line fails each (`dataDirNotADirectory`),
saying bridge serve will not start, which serve, refusing a data directory
it cannot prepare, makes true: "bridge serve will not start: the data
directory D is a regular file, not a directory", hint "move it aside, or set
dataDir in bridge.yaml to a directory serve can make or use"; "… the data
directory D leads to T, a regular file, not a directory" and "bridge serve
will not start: D is a symbolic link to nothing, and serve cannot make D
through it", hint "point the link at a directory, or set dataDir in
bridge.yaml to one". A data directory below a link to nothing is still not
there to the inspection (its own entry cannot be reached), and the walk
fails it as before, now saying bridge serve will not start too. An
inspection or permission error stays a warn, never a fail: the service's
user may read what this one cannot. Both doctors carry the line word for
word: `TestADataDirectoryThatIsNoDirectoryFailsThePlayersStorageLine` (the
real inspector, which never answers a link to nothing there as
`fs.ErrNotExist`) and
`TestBothDoctorsJudgeADataDirectoryThatIsNoDirectoryAsServeDoes` (bridge
doctor's run, exit 1, and the console's, over a regular file; the warn below
a directory this user cannot search), with atomicwrite's
`TestInspectMediumRefusesARootThatIsNotADirectory`.

*B659 (2026-11-02): one walk with the data-dir line.* A data directory below
a regular file, or below a link to one, was still a warn here, "not checked:
the data directory D cannot be inspected: not a directory": the inspection's
`filepath.EvalSymlinks` answers it with a bare ENOTDIR that names no entry,
while serve refuses it (MkdirAll's ENOTDIR at the entry). Every path answer
of the inspection (`ErrRootNotADirectory`, `fs.ErrNotExist`, the bare
ENOTDIR) now sends the line to the walk up the data directory's path that
bridge doctor's data-dir line takes and serve's refusal reads
(`dataDirOnItsWay` over `fsutil.BlockingEntry`, the entry B659 below), and
the line says what the data-dir line says, word for word: such an ancestor is
a fail, "bridge serve will not start: A is a regular file, not a directory,
and serve cannot make D below it" (hint "move it aside, …"), or "… A leads to
T, a regular file, not a directory, and serve cannot make D through it" (hint
"point the link at a directory, …"); the owner's decision, since serve refuses
it. The shapes at the data directory and a link to nothing above it keep
their words (`dataDirNotADirectory` and the walk's own fail are gone into
`dataDirBlocked`). A walk that finds nothing in the way of what the
inspection could not reach (the path changed in between) is not checked, a
warn naming the inspection's error, never "not there yet"
(`TestThePlayersStorageLineTrustsNoWalkThatContradictsItsInspection`, and its
unix half `TestThePlayersStorageLineTrustsNoWalkThatFindsNothingInTheWay`,
since on Windows `syscall.ENOTDIR` is ERROR_PATH_NOT_FOUND, an absence). An inspection or
walk error that names no entry in the way stays a warn: the link cycle and the
directory this user cannot search of `TestNoErrorOfThePlayersStorageLineReadsAsOK`,
whose ancestor-that-is-a-regular-file case went with this change.
`TestThePlayersStorageLineSaysWhatTheDataDirLineSays` (unix, the player on, a
stand-in Linux box, the real inspector) requires the two lines to fail every
shape serve refuses alike.

A refusal is a fail, "the
player will not start: " and the writer's own refusal, whose hint puts the data
directory on persistent storage, or for `ErrOverlayBind` on the overlay's own
mount or a filesystem that is not an overlay; and storage the check takes is
ok, "<dataDir> is on <storage>; serve checks the rest as it starts the player",
the storage "Volumio's data partition (mmcblk0p3, ext4)" where the check names
it and "storage in which the check finds no volatile layer" otherwise. The
directories' barriers, the DAC's binding and serve's other gates still decide
at the start, so no ok line says the player will start. The console's doctor
(`adminDoctorRunner`) builds the same Deps (`buildDoctorDeps`), so it carries
the line word for word; `bridge init`'s preflight sets no `PlayerStorage`. Run
appends the line after its own checks and before the output checklist, which
stays last. The two seams, `playerStorageGOOS` and `inspectPlayerStorage`, are
package vars only tests change, never in parallel.

Pinned by `TestThePlayersStorageLineSaysWhatTheWritersCheckFound`,
`TestBridgeDoctorNamesThePlayersStorage`,
`TestTheConsolesDoctorNamesThePlayersStorageAsBridgeDoctorDoes`,
`TestRunPrintsThePlayersStorageBeforeTheChecklist`, and since round 2
`TestADataDirectoryALinkToNothingStandsInIsNoneServeMakes`,
`TestServeCannotMakeADataDirectoryThroughALinkToNothing` and
`TestNoErrorOfThePlayersStorageLineReadsAsOK` (unix, the real inspector). The
writer's side is `ops/History-rules-config-lifecycle.md`, B603.

## B659 — bridge doctor's data-dir line (2026-11-02)

- **`bridge doctor`'s `data-dir` line says, for every config that loads, whether serve's preparation (`prepareServeDataDir`) can make or use the data dir, from what stands on its path by Lstat and Stat with no write, one source for the CLI and the console's doctor (`doctorDataDir` in `buildDoctorDepsFor`, `doctor.Deps.DataDirPreparation`), placed right after config-dir: each shape serve refuses (a regular file, a link to one, a link to nothing, at the data dir or above it) is a fail saying bridge serve will not start, naming the entry in the way and its fix; a directory, a link to one, and a data dir not made yet below either are ok, unless the record beside the config names that data dir and it holds neither its database nor its lock file, or since B741 not the identity the record holds, or the record or the marker does not read, a fail in serve's refusal's words (B651, scanner.md; a record or a marker this user cannot read a warn, not checked); a walk that an error other than an entry's absence stops (a permission error, a link cycle) is not checked, a warn; a config found or named that does not load is not checked, a warn, in config-file's terms (`doctor.ConfigFile.NotGradedReason`); a run that finds no config, and init's preflight, have no line; serve's refusal and both doctor lines read one walk, `fsutil.NotADirectory` and `fsutil.BlockingEntry`, which asks os.Stat, as os.MkdirAll does, whether an entry leads to a directory** (2026-11-02, backlog B659; an ancestor that is a regular file a fail by the owner's decision; a review of the brief). **Don't give the line a write or a walk of its own, judge a data dir from a config that did not load, fail a permission or inspection error, or ask whether the data dir can be written (serve's preparation does not).**

*The gap* (B606's follow-up). bridge doctor had no line on the data
directory as such. The player-storage line, which since B606 fails a data
directory serve refuses, exists only for a config that asks for the player on
Linux, so with the player off a data directory serve will not start on went
unreported: tls-cert finds no pair there, "absent (init will mint)". Measured
on main (18acfb52) through `doctorCmd`, the player off and the data directory
below a regular file: "13 ok, 7 warn, 0 fail" and "all clear.", while serve
exits 1 on it. `bridge init`'s preflight and the console read the doctor, so
an operator who set `dataDir` to a file, or whose NAS link dangles at boot,
saw a passing report and a serve that exits 1 (under systemd, a restart loop
with serve's refusal in the journal).

*The line.* `dataDirCheck` (`cmd/bridge/doctor_data_dir.go`), which
`buildDoctorDepsFor` wires as `doctor.Deps.DataDirPreparation` and
`doctor.Run` places right after config-dir, so bridge doctor's report, the
console's (`adminDoctorRunner`) and the launcher's row carry it word for
word. It walks up the data directory's path (`fsutil.BlockingEntry`) to the
first entry that is there and judges it (`fsutil.NotADirectory`), by Lstat
and Stat, writing nothing:

- Each shape serve's preparation refuses is a fail, "bridge serve will not
  start: …" (`dataDirBlocked`): at the data directory, "the data directory D
  is a regular file, not a directory", "the data directory D leads to T, a
  regular file, not a directory" and "D is a symbolic link to nothing, and
  serve cannot make D through it"; above it, "A is a regular file, not a
  directory, and serve cannot make D below it", "A leads to T, a regular
  file, not a directory, and serve cannot make D through it" and "A is a
  symbolic link to nothing, and serve cannot make D through it". A link's fix
  is "point the link at a directory, or set dataDir in bridge.yaml to one",
  any other entry's "move it aside, or set dataDir in bridge.yaml to a
  directory serve can make or use". An ancestor that is a regular file is a
  fail by the owner's decision, as serve refuses it; a link to a regular file
  above the data directory is one of the shapes too (Codex's check).
- A directory there, or a link to one, is ok, "D is a directory", and a data
  directory not made yet below one is ok, "D does not exist yet; bridge serve
  makes it".
- An Lstat on the way, or a Stat of the entry there, that fails for another
  reason than an entry's absence is not checked, a warn naming the data
  directory and the error, with the player-storage line's hints
  (`dataDirNotChecked`): a permission error the service user's, any other (a
  link cycle, a link through a regular file) the path's. Serve refuses such a
  path too, its MkdirAll failing, but with no shape it names, and the
  service's user may read what this one cannot: "the same verdict as serve"
  covers the path's shapes alone (Codex's check).
- A config the lookup found or was named and could not load names no data
  directory the report can trust, so the line is "not checked", a warn
  (Codex's check), never a verdict on a guess: "not checked: the config that
  sets the data directory does not load", "… is not readable by this user"
  or "the named config does not exist", config-file's own reason
  (`doctor.ConfigFile.NotGradedReason`), hint "config-file above says why;
  the data directory is checked once the config loads". A run that finds no
  config, before bridge init, has no line: no config is there for serve to
  refuse. `bridge init`'s preflight sets none: init makes the data directory
  itself (`mkdir data dir`, exit 1) before it writes the config.

Whether the data directory can be written is not asked, as serve's
preparation does not ask it: the lock's fallback and the player's preflight
say that.

*One walk.* Serve's `notADirectory` and `blockingEntry` moved to
`internal/fsutil` (Argon's idea on B606; Codex's check: reuse them before
writing a new walk): `fsutil.NotADirectory` says what stands at an entry
(`fsutil.EntryInTheWay`: the entry, whether it is a link, where its links
lead, what it is), and tells an entry it cannot read (its error) from a
directory (nil, nil); `fsutil.BlockingEntry` answers the nearest entry that
is there, what stands there and the walk's error apart. Serve's
`whyNotMade` and `prepareServeDataDirWith` read them and say what they said
for each shape (`TestPreparingTheDataDirectoryRefusesWithItsPathAndItsCause`
and `TestThePreparationNamesTheEntryInTheWayBelowWhichMkdirAllFailed` pass
unchanged). One reading changed: whether an entry os.Lstat calls no directory
leads to one is asked of os.Stat, as os.MkdirAll asks it, so a Windows
junction to a directory, which os.Lstat reads as an irregular file since Go
1.23 (a name surrogate gets no ModeDir), is no entry in the way, and a
junction whose target is gone is in the way, named "an irregular file" as
serve named it; the data-dir line would otherwise fail a junctioned data
directory serve takes (`TestNotADirectoryTakesAJunctionToADirectory`, Windows
only, compiled here). The player-storage line judges every path answer of
its inspection by the same walk (`dataDirOnItsWay`), so the two lines say one
thing of a data directory serve refuses (the B659 paragraph under B603
above). `internal/fsutil/` is a guarded prefix: qualificationVersion 27
(`ops/b470-native-qualification.md`; 26 on its branch, raised at the merge
over B621's 26); nothing in the player calls the new functions.

Pinned by `TestBothDoctorsFailEveryDataDirectoryServeRefuses` (serve's own
table, `unusableDataDirs`, with serve's preparation refusing each and no
player-storage line beside it), `TestTheDataDirLineSaysWhatStandsInTheWayAndItsFix`,
`TestBothDoctorsTakeADataDirectoryServeCanPrepare`,
`TestTheDataDirLineIsNotCheckedWhereTheConfigCannotBeLoaded`,
`TestTheDataDirLineIsAWarnWhereThePathCannotBeInspected` (unix),
`TestThePlayersStorageLineSaysWhatTheDataDirLineSays` (unix), doctor's
`TestRunPrintsTheDataDirLineAfterTheConfigDir` and
`TestNotGradedReasonSaysWhyAConfigWasNotGraded`, and fsutil's
`TestEntryInTheWaySaysWhatStandsThere`,
`TestNotADirectoryNamesAnEntryThatIsNoDirectory`,
`TestBlockingEntryFindsTheEntryInThePathsWay` and
`TestTheWalkUpAPathSaysWhatItCannotRead` (unix); the record is in
`ops/engineering-log.md`, 2026-11-02, B659.

## B676 — bridge doctor's player-dac line (2026-11-03)

- **`bridge doctor`'s `player-dac` line says, on Linux for a config that asks for the player, whether the process it checks may open the player's DAC node for playback, one source for the CLI and the console's doctor (`doctorPlayerDAC`, `doctor.Deps.PlayerDAC`, placed right after player-storage): the config's binding resolved by the player's own machinery (`playback.BindingLocator` over the box's trees, one bounded reading at a time), the endpoint's own node (`alsapcm.Endpoint.Path`) lstat'ed for its group (named by its gid, `audio` only where the group database names none) and asked with the raw `faccessat2` (R_OK|W_OK, AT_EACCESS), which opens nothing; refused is a fail by its cause (the user not in the group and no ACL: usermod only for a resolved user name (otherwise add the account to the group by name), then the restart of `user@<uid>.service` on systemd, or a new login and bridge start without systemd; in it, in a process older than the membership: the restart; refused despite the group: the mode, the ACL or a security module); allowed is ok, never a word on the DAC being free; bridge doctor checks its own credentials and warns where its login has the group and the running bridge (`server.pid`, `/proc/<pid>/status`'s Groups) does not; the console's doctor checks the serving process, and says when the config names another DAC than its player started with; ENOSYS or EPERM from the check, a DAC not connected or ambiguous, a missing node, and, for `bridge doctor`, root or another user than the running bridge's are not checked, a warn (the console's doctor in a serving process that runs as root reports the access that process has)** (2026-11-03, backlog B676). **Don't fall back to the mode bits (`unix.Faccessat`), open or hold the node, take the control node for the playback one, call an absent DAC a permission failure, word ok as the player playing, or ask the host's `/dev/snd` from a test (`hostDACNodes`, which the suite's TestMain refuses and records).**

*The gap.* On Linux the player opens its DAC's node under `/dev/snd`, which
the audio group owns. A desktop login opens it through logind's seat ACL; the
bridge runs as a systemd user service kept alive by lingering, often with
nobody at the seat, so it has neither the ACL nor, until its user joins the
group and its user manager restarts, the group. Nothing said so before a
play: the doctor's player checklist is MPD's alone (`output_checklist.go`),
and the player's open refused the node with `permission_denied` in the log
alone.

*The line.* `playerDACCheck` (`cmd/bridge/doctor_player_dac.go`), which
`buildDoctorDepsWith` wires as `doctor.Deps.PlayerDAC` for every config that
loads and `doctor.Run` places right after the player's storage line, before
the output checklist. No line off Linux, nor for a config whose player is off
or refused (the storage line says why). A player with no DAC bound is not
checked, saying how to bind one. Otherwise:

- The binding is resolved as the player's backend resolves it at every open,
  `playback.BindingLocator` over the box's `/proc` and `/sys` (hostTrees), on
  one reading within 3 s, on a goroutine of its own and one at a time (a
  slot per host, as the console's readings take one): a reading the kernel
  holds is abandoned to return on its own and its slot let go then, and the
  next line says an earlier reading has not returned. Every state but
  available (`device_missing`, `device_ambiguous`, …) is "the bound DAC is
  not connected now", a warn, never a permission failure (Codex).
- The node is the endpoint's own, `/dev/snd/pcmC<card>D<device>p`, the one
  `alsapcm` opens O_RDWR; the control node is not an equivalent test
  (Codex). lstat, its link not followed as the open's, gives its group and
  whether it is a character device: a node not there is not connected, and
  one that is no character device is not checked.
- The access is the raw `faccessat2(AT_FDCWD, node, R_OK|W_OK, AT_EACCESS)`:
  the effective uid and gid and the supplementary groups, and the node's
  ACL, judged as an open judges them, and nothing opened, so no stream the
  player or another process holds is disturbed. Never `unix.Faccessat`,
  which on ENOSYS or EPERM falls back to the mode bits and so ignores an
  ACL; ENOSYS (before Linux 5.8) and EPERM (a seccomp filter, say) are not
  checked, never ok and never a fail (Codex).
- The group is named by its gid from the group database, `audio` only where
  it names none (Argon).
- Refused (EACCES) is a fail by its cause: the account not in the group
  (os/user's GroupIds, the group database's, never the process's) and no ACL
  letting it, whose fix is the installer's two lines (`sudo usermod -aG
  <group> <user>`, then `sudo systemctl restart user@<uid>.service`, or a
  reboot, sudo written only where the box has it, and what the restart
  costs). The restart is printed only where `/run/systemd/system` is a
  directory, as in the installer, never on the presence of systemctl or
  loginctl alone. Without systemd, log in again (or reboot) and start the
  bridge from that new login. If LookupId fails, keep the uid in the
  diagnosis and the manager unit, but withhold usermod and ask to add the
  account to the group by its user name. Neither changes the verdict;
  the account in it, the process not, a process started before the
  user joined, whose fix is the restart; the process in it and still
  refused, the node's mode, its ACL or a security module (AppArmor,
  SELinux), whose fix is to read them.
- Allowed is ok, saying it was asked with faccessat2, which opens nothing,
  and that whether the DAC is free, and plays, the player finds as it opens
  it (Argon): never a word that playback will work.

*Bridge doctor and the console.* The console's doctor (`adminDoctorRunnerFor`,
on `servingDACHost`) runs in the serving process, whose credentials are the
bridge's, so its probe is the service's own (Codex). Bridge doctor checks its
own credentials (`cliDACHost`), and beside them reads the running bridge:
the pid its pid file holds, taken only for a process whose command line is a
bridge serve, its effective uid and gid and its Groups line from
`/proc/<pid>/status`, through hostTrees' `/proc`. It warns where its own
access comes through the node's group and the running bridge is not in it,
the case a fresh SSH login after the usermod shows while the lingering
service still fails (Argon); and where its own login is the one older than
the membership while the running bridge has the group, it warns rather than
fail, since the player would open the node. Run as root, which may open any
node, or as another user than the running bridge's, it is not checked. The
saved settings and the boot binding: both doctors grade the config's binding,
what the next start opens, as every other line grades the config; the
console's line says when the running player started with another, which it
opens until the restart (Codex P2: the console tells them apart, as
`serve_player_console.go`'s `pending` does).

*Tests.* The judgement runs on a fake box (`dacBox`), each seam a test's: the
cases the brief names (access by an ACL, stale process groups, an absent or
an ambiguous DAC, a missing node, an unsupported probe, denial despite
membership) and the rest above. The real calls run on Linux over files of
the test's own (`TestAccessForPlaybackAsksTheKernelAsAnOpenWould`: read and
write allowed, read alone, write alone and neither EACCES, a missing file
ENOENT, lstat a link's own). The wiring runs the real locator over the GO
bar's trees to card 5's node through both doctors, and the console's default
host over the suite's empty hostTrees. `hostDACNodes`, the one name for the
host's nodes, refuses and records in the suite's TestMain, which fails the
binary on a record, as it does on a PCM open. The record is in
`ops/engineering-log.md`, 2026-11-03, B676.

*Round 2 tests.* `TestDACAdviceKeepsAnUnresolvedUID` injects a failed user
lookup, retains the kernel credentials and checks both doctors' FAIL line,
no usermod, and the numeric manager unit. `TestDACAdviceWithoutSystemd`
checks joining, stale process groups, and a CLI login whose groups are newer
than the running bridge's, preserving FAIL/WARN and asking for a new login
without a systemd command or manager claim. These cases bind no sockets.

## B744 — serve's mDNS responder and the host's converted name (2026-11-07)

- **Serve's mDNS lifecycle says, when its responder fails to start, that the `.local` endpoint only the bridge's own responder answers will not resolve while mDNS is down (`advertise.OwnResponderEndpoint`: the host's name in its IDNA ASCII form, which /v1/health, the pairing QR and the doctor keep listing from the setting), and hands the responder the host-name probe the endpoints and the certificate read (`advertise.ReportedHostname`, `mdns.Config.HostnameSource`)** (2026-11-07, backlog B744). **Don't keep a state of the responder's failure, change what is published over it, or let the responder read the host's name but through that probe.**

*The failure's line.* Since B739's second round a host name that is not
ASCII is advertised in its IDNA ASCII form (`xn--f1ai0a.local` for `Жук`),
which no responder on the LAN publishes but the bridge's own, so its
`.local` endpoint is listed only while `mdns.enabled` is on
(`advertise.Params.MDNS`). That is the setting, not the responder: one that
fails to start leaves the endpoint listed in /v1/health, the pairing QR and
the doctor's `pairing-url`, and nothing answers it. The owner asked for a
diagnostic and no new state: `mdnsLifecycle.Set` prints, after "mDNS
advertise failed (non-fatal)", that the advertised
`https://<name>.local:<port>` will not resolve while mDNS is down, that only
the bridge's own responder answers it, and that /v1/health and the pairing
QR keep listing it while `mdns.enabled` is on. `advertise.OwnResponderEndpoint`
is that endpoint, or "" where none is published that the bridge alone
answers (an ASCII name, which the system's responder answers; no name; a
container's generated one): one helper with `Endpoints`' own
(`localEndpoint`), read through the same host-name probe at the call,
keeping nothing. What is published is unchanged. `mdnsLifecycle.start` is a
per-instance seam (nil is `bridgemdns.Advertise`), through which
`TestAFailedResponderSaysTheConvertedLocalNameWillNotResolve` forces the
failure: the line for `Жук`, and the failure's line alone for an ASCII name
and for a name with no valid form.

*The responder's name.* The responder took its SRV target and `host=` from
`os.Hostname` (`mdns.Config.advertisedHost`), while /v1/health's `.local`
endpoint and the certificate read the name through `advertise`'s host-name
probe, which `SetHostProbeForTest` moves. In production both are
`os.Hostname`; under a test's probe they differed, and no test asked the
responder: `TestServeOnAHostWhoseNameIsNotASCII`'s mDNS-on row pinned it to
loopback and asked nothing. Asked (below), the started responder left
`xn--f1ai0a.local` unanswered and answered the name the system reports
(checked at the red commit). `mdns.Config.HostnameSource`, read at each
rebuild where `Hostname` is empty (nil is `os.Hostname`), is the probe the
lifecycle hands it (`advertise.ReportedHostname`), so the responder
publishes, and answers for, the name the bridge advertises. It is read only
in a rebuild, under the lock Close takes, so nothing reads the probe once
serve stops.

*The question.* `mdns_query_test.go`'s querier asks the started responder
as a LAN client asks: an A question for the `.local` name /v1/health lists,
from a UDP socket bound to one selected interface's IPv4 address, sent to
224.0.0.251:5353 out of that interface (`SetMulticastInterface`) with
multicast loopback on, so the responder, pinned to the same interface
(`pick`), hears it on this host. hashicorp/mdns answers every question by
unicast to the address that asked (`Server.sendResponse`), which the socket
reads, so neither side depends on the host's default multicast route (a
Docker bridge, a VPN). The interface is chosen before the responder starts
(`newMDNSQuerier`): up, able to multicast, no loopback or point-to-point
one, holding an IPv4 address, on which a socket joined to the group hears a
question the querier sends there (a probe with a nonce, within 2 s). Where
none qualifies, and on Windows as internal/mdns's live tests, the row pins
loopback as before and records a skipped subtest, "the responder answers
the name it advertises", saying why. Once the responder has started, no
answer carrying the interface's address within 10 s (the question asked
again every half second) is a failure, never a skip, and says what came
back instead. An answer is taken by its address because another responder
on the host may answer for the same name: internal/mdns's live test
publishes `xn--f1ai0a.local` on loopback, and on Linux a socket joined to
the group on one interface also takes the group's datagrams arriving on
another where a socket joined (`IP_MULTICAST_ALL`, which hashicorp/mdns
leaves on). A probe measured it both ways on legion0, and that test's own
question takes its answer by its address too (ee885b74). On legion0 the
responder is pinned to enp4s0 and answered at once.

## B745 — the player's DSD state in a snapshot, and a restore where no directory can be synced (2026-11-07)

- **A snapshot carries the player's DSD state (`player-dsd.json`) as its bytes beside the player's identity, and a restore writes both durably, ahead of the snapshot's other files; where no directory can be synced (Windows), a restore of a snapshot holding either refuses before anything is written, naming each of the player's files it holds and the way through, removing them from a copy of the snapshot, which then restores the rest while the box keeps its own** (2026-11-07, backlog B745; the owner's decision to refuse the DSD state as the identity is refused, kept). **Don't restore the DSD state or the identity where its write cannot be made durable, refuse them without naming the way through, or write anything before that refusal.**

*Why a bullet here.* The DSD state's backup and restore rules are in
`player.md`'s DSD-state bullet (B728 B3), which loads with the player's
packages. `internal/backup`, which carries the file, loads `cli-serve.md`
and `config-lifecycle.md`, and neither named it, so a session changing the
backup met no rule for its newest file.

*The refusal.* Both of the player's files are written through the strict
writer (`atomicwrite.WriteBytesDurable`), which refuses where the platform
has no directory barrier (`ErrNoDirectoryBarrier`: Windows, where the
player does not run). A Linux box's snapshot holds both once its player has
run, so its restore on Windows was refused, and the identity's refusal
("restore player reservation: atomicwrite: this platform cannot fsync a
directory, so no write here is made durable: unsupported operation") named
no way through; the DSD state's own refusal did (`restorePlayerDSD`). The
owner decided in B728 that the DSD state is refused as the identity is, not
skipped, and that stands. `RestoreWithOptions` now asks once, after it has
read both files from the snapshot and compared the config, before the first
write (`atomicwrite.HasDirectoryBarrier`, which reads the barrier the
strict writer reads, so a test's `SetSyncDirForTest(nil)` moves both), and
refuses through `playerFilesNeedABarrier`: wrapping `ErrNoDirectoryBarrier`,
naming every one of those files the snapshot holds (`player-uuid`, with
`player-ids.json` where the manifest lists it, and `player-dsd.json`),
saying nothing was restored, and giving the way through, removing them from
a copy of the snapshot, which then restores the rest while this box keeps
its own. `restorePlayerDSD`'s refusal stays behind it.

*Pinned natively.*
`TestARestoreWhereNoDirectoryCanBeSyncedRefusesThePlayersFilesNamingTheWay`
takes a snapshot where directories sync and restores it with the barrier
taken away (the existing seam, so it runs on every OS), for the identity,
the DSD state and both: the refusal matches `ErrNoDirectoryBarrier`, says
nothing was restored and names each file in the way through, nothing is in
the box, and a copy of the snapshot without those files restores the rest
and writes neither of the player's files. With the check removed (control
C745-1) the identity's rows go red, and with the DSD state's writer made
non-durable as well (C745-2) every row does, with the DSD state's own
refusal tests. The record is in `ops/engineering-log.md`, 2026-11-07, B745.
## B727 — every command asks the data dir's record, and serve says its refusal once (2026-11-07)

- **Every command but serve that makes, opens or writes the data dir asks the check serve makes of the record beside its config, right after its config loads (`refuseDataDirAway`: the record beside the file the config's name opens, as bridge doctor reads it, and `checkServeDataDirRecord`), and refuses a data dir the record names that holds neither `bridge.db` nor `server.lock` (and since B741 every other cause of the check's, the next bullet), exit 1, in serve's first sentence under its own name, saying that it makes and writes nothing there, to mount the volume and run it again, and how to go on from a data dir moved on purpose (set `dataDir` to where it is now, which the record does not name) or removed on purpose (remove the record): scan, the render commands, analyze, variants move, artwork, enrichment misses and retry, duplicates, library add and remove, pair, token rotate, expire and revoke, admin reset-password, sign-out-everywhere and login-link, cert rotate, backup, tsnet auth, status and logout, update but under `--check`, init's rewrite before its preflight, init's run that keeps the config before it prepares the data dir (since B664), and, through `holdDataDirForMutation` before it prepares and locks, restore, reset-player, manifest clear-missing and the DAC bind; and serve says its own refusal once per state: a note beside the record (`.bridge.yaml.datadir.refused`), written only into the directory the record was read from (`atomicwrite.WriteBytesInExisting`), names the data dir refused, its cause and the identity its record held (B741), and when it was said, a start says the refusal where the note names another data dir, cause or identity, or none, or is a day old, and always to a terminal, and the first start after it that gets past the data dir's preparation and its lock removes the note and says at Info how the refusal ended: that the data dir is back where the note names the data dir its config names and that data dir held before the preparation the identity the refusal was of, or, for a record that held none, its database or its lock file (`dataDirBack`), and otherwise that the refusal no longer applies** (2026-11-07, backlog B727 items 2 and 5, and its round 2). **Don't let a command make, open or write the data dir before the check, ask it of a read (doctor, status, logs, token list, cert info, update --check), ask it in `manifest.OpenStore`, tell the operator of a data dir moved on purpose to remove the record, keep the note in the data dir or write it through a writer that makes its directory, let the note's write decide what serve refuses or how it exits, say how a refusal ended before the data dir is prepared and its lock taken, or say a data dir is back that the note does not name or that held neither file, or since B741 not the refused identity, before the preparation.** `TestEveryCommandThatWritesTheDataDirRefusesItWhileItsVolumeIsAway` (tsnet auth and status run whole, their tsnet server stood in for: `tsnetCommandServer`), `TestTheDiagnosticsStayAvailableWhileTheDataDirsVolumeIsAway`, `TestACommandOverAnInstallWithNoRecordMakesItsDataDirAsBefore`, `TestUpdateAsksTheRecordBeforeItAsksForARelease`, `TestServeSaysItsRefusalOncePerState`, `TestServeSaysTheRefusalOfADataDirItsNoteDoesNotName`, `TestServeSaysItsRefusalToATerminalAtEveryStart` (Linux), `TestAStartThatCannotRemoveTheNoteSaysSo`, `TestServeSaysItsRefusalAtEveryStartWhereItCannotKeepTheNote`, `TestTheRefusalsNoteMakesNoDirectory`, `TestTheEndOfARefusalIsSaidAsItIs` and `TestTheEndOfARefusalCallsBackOnlyTheDataDirItRefused` pin it.

*The gap* (B727's second item). B651 gave serve the refusal and left every
other command as it was. Over an install whose record names its data dir,
on a volume whose mount point is bare, each of 28 commands run through
`run`'s dispatch on main (49071fbf) went on, and 22 made a `bridge.db` or a
`server.lock` under the bare mount point: `manifest.OpenStore` makes the
data dir and an empty database (scan, upscale, optimize, render, analyze,
variants move, artwork, enrichment misses and retry, duplicates, library add
and remove), and a command that takes the data dir's lock its lock file
(restore, reset-player, manifest clear-missing, the DAC bind); pair made
`tokens.json`, admin reset-password `adminauth.json`, cert rotate and init's
rewrite a TLS pair, backup a snapshot. Either file has the next serve take
the bare mount point for the data dir it served from, and start on an empty
database with a new TLS pair, which unpairs every device: B651's own defect,
reached through another command.

*The check* is the command's, right after its config loads and before
anything that makes, opens or writes the data dir: `refuseDataDirAway` asks
`checkServeDataDirRecord` of the record beside the file the config's name
opens (`dataDirRecordPath`, as bridge doctor reads it: a command has no boot
read whose file serve keeps to), so the doctor, serve and every command
answer one state alike. Never in `manifest.OpenStore`, which knows a
database path and not the config whose record names the data dir, and which
the doctor's reads and serve after its own check open too. No record is no
check: a fresh install, init's first run and an install no serve has run on
are refused nothing, and a record of another data dir (one moved on purpose
and set where it is now) refuses nothing either. Init has three paths kept
apart: a first install has no config whose record it could ask, a run that
keeps the config wrote nothing in the data dir and asked nothing (until
B664, which has it ask before it prepares the data dir: B664's entry), and
a rewrite (`--force`, or yes at the prompt) asks before its preflight, which
would grade a certificate it cannot see there. `bridge update` asks it but
under `--check`, which reads, and before it asks GitHub for a release, since
its install writes its marker in the data dir. The reads ask nothing:
doctor, whose data-dir line fails the state in serve's words, status, logs,
token list, cert info and update --check. The refusal is serve's first
sentence under the command's own name, then that the command makes and
writes nothing there, to mount the volume and run it again, and how to go on
(`commandRefusal`).

*A data dir moved on purpose.* B651 said to remove the record for a data dir
removed or moved on purpose. Over a moved one that has the next command make
an empty data dir at the old path, and the next serve start there. The
refusal, the doctor's fix and serve's now say: moved, set `dataDir` in
bridge.yaml to where it is now (the record names the old place, so nothing
is refused, and the next serve records the new one); removed, remove the
record (`onPurpose`).

*Once per state* (B727's fifth item). The service manager starts serve again
until the volume is mounted (systemd's unit every 2 s, launchd, the SCM's
recovery, a container's restart policy), and each start printed the whole
refusal: three starts on main, three refusals said, nothing kept. Each start
is a new process, so the state lives on disk: a note beside the record,
`.bridge.yaml.datadir.refused` in the config's directory, never in the data
dir, which is the bare mount point, holding the data dir refused as its
config gives it and when the refusal was said (`sayServeRefusal`). A start
says the refusal where the note names another data dir or none, or was
written a day or more ago (the variant watcher's latch's rule, so a journal
read later has a line of the day), and always to a terminal, a start by hand
(`writesToATerminal`); then it writes the note. The first start after it
that gets past the data dir's preparation and its lock removes the note
and says at Info how the refusal ended (`endServeRefusal`; round 2, below).
A note that cannot be written leaves the next start to say the refusal again
(`TestServeSaysItsRefusalAtEveryStartWhereItCannotKeepTheNote`); what serve
refuses, and its exit, are the same either way. The one write whose failure
quiets a refusal is the removal: a note the start that found its data dir
cannot remove keeps the next refusal quiet until a day after the last was
said, which that start says at Warn (`TestAStartThatCannotRemoveTheNoteSaysSo`).
The record is in `ops/engineering-log.md`, 2026-11-07, B727.

*Round 2* (the review of #1431, 2026-11-07), each point confirmed red first.

*The note makes no directory.* `sayServeRefusal` wrote the note through
`atomicwrite.WriteBytes`, which makes the file's directory first: a config
directory inside the data dir, on the volume that went after the record was
read, was made again for the note, and with it the data dir being refused,
in the bare mount point (`TestTheRefusalsNoteMakesNoDirectory`, red with
`bridge/config/.bridge.yaml.datadir.refused` made there). The note goes
through `atomicwrite.WriteBytesInExisting` now (config-lifecycle.md), which
makes no directory and fails as its staging's create does, writing nothing;
a note it cannot write leaves the next start to say the refusal again, as
before.

*How a refusal ended, said after the lock and only as it is.*
`endServeRefusal` ran at the record's check and said the data dir "holds
its database or its lock file again" wherever the check passed: with
`dataDir` set to another directory, with the record removed and the volume
still away (serve then makes the data dir anew), and before the preparation
and the lock, either of which can still refuse the start (another serve
holding the lock, a regular file where the data dir goes), whose note it
had removed. It runs once the data dir is prepared and its lock taken, or
serve goes on without it, and says the data dir is back only where the note
names the data dir this start's config names and that data dir held its
database or its lock file before the preparation (`dataDirBack`, read before
the preparation and the lock make the data dir and the lock file); and
otherwise that the refusal no longer applies, naming both data dirs. The
record is not asked there: the line is about what the data dir holds, which
no record changes. A note naming another data dir than the config's, one a
start that could not remove it left, ends in the second line.
`TestTheEndOfARefusalIsSaidAsItIs` (five starts after a refusal) and
`TestTheEndOfARefusalCallsBackOnlyTheDataDirItRefused` (the two conditions).

*The reads, pinned.* bridge doctor, `--fix` or not, logs (a log of the
test's own at `packaging.DefaultLogPath`'s path under a home of the test's)
and update --check (its release check asked of a server of the test's own,
`updateReleases`, so that it asks nothing of GitHub) are rows of
`TestTheDiagnosticsStayAvailableWhileTheDataDirsVolumeIsAway`: each refuses
nothing, exits as it would, and makes nothing under the bare mount point.
The doctor reaches no store open in the refused state, so its open needs no
gate on the data-dir line: every open asks first whether `bridge.db` is
there, and the refusal is of a data dir that holds none. (B741 made this
false: a data dir it refuses can hold a database, and the doctor's store
probes now open nothing in a data dir the record refuses: B741's entry.)

*tsnet auth and status as they exit.* The table's tsnet row called the gate
the two share and mapped its error to exit 1 itself, so it could not see
either command's own mapping: with either exiting 0 past its gate's
refusal, the row stayed green. Its rows run `bridge tsnet auth` and `bridge
tsnet status` whole, through `run`'s dispatch, with the tsnet server each
builds past its gate stood in for (`tsnetCommandServer`, `newTsnetServer`
in production), so a gate that let one through brings no node up on the
tailnet, makes no state dir in the data dir, and fails its row. The refusal
names the subcommand, since bare `bridge tsnet` is no command to run again.
The record is in `ops/engineering-log.md`, 2026-11-07, B727's round 2.

## B741 — the data dir's record gains an identity (2026-11-08)

- **Serve keeps the data dir's identity, a random id minted once, in a marker in the data dir (`data-dir-id.json`, readable by its group and others) and in the record beside the config: the marker written durably once the database is open and before the record gains the identity (staged, its bytes synced, renamed, synced where it is through a handle of its own, opened for reading as a file off Windows (`fsutil.OpenAsFile`, which refuses a named pipe at once) and for writing on Windows, whose `FlushFileBuffers` needs it, so that there alone a marker serve may not write is never taken up, and its directory synced: `markerDurability`, each step a seam on the serve instance), the identity the one the marker or the record holds, never a second one minted, a marker a start before left taken up only once synced where it is, and only serve writing the marker; a marker or a record serve cannot write never refuses the start, which goes on with B651's protection alone and says so at Warn, and no write of the record drops or replaces the identity it holds of its data dir or follows a marker that does not read or cannot be inspected at the write: each leaves the record as it was. The check, still keyed on the record naming the data dir, refuses one holding `server.lock` or `bridge.db` and no marker while the record holds an identity (gap 2), one holding another identity, a marker that does not read, and a record that does not read (a link to nothing among them, `errLinkToNothing`, an entry a read missed and its lookup then found read again once first, and looked up once more where that read misses too, `readAgain`), its own state and never no record, each through `dataDirGoneError` with a cause and words of its own beside today's recovery advice, in serve, both doctors and every command `refuseDataDirAway` guards, a record or a marker this user cannot read being bridge doctor's warn, not checked, and a command's refusal saying to run it as the user the service runs as (serve's, to make it readable by that user), and no doctor probe, the player checklist's proof of the library's paths among them, opening the database of a data dir the record refuses (`doctorStoreGate`, asked at each call: `errStoreOfARefusedDataDir`, or `errStoreNotChecked` where this user cannot read the record or the marker; a stray database in the bare mount point, which a store open migrates); the refusal note is keyed on the data dir, the cause and the identity, and the end of a refusal calls back only a data dir holding the identity it was of. A record written before B741 holds none and is taken up at its first start, so the `rm bridge.db*` reset still starts and gap 2 closes from the first marker on; what stays open is named by backlog B813** (2026-11-08, backlog B741; the reviews of its design and of its brief, and of #1441's first and second rounds). **Don't mint an identity where the marker or the record holds one, let the record gain one before the marker holds it durably (one a start before left included), drop a step of the marker's durability from what its test records, refuse a start over a marker or a record it could not write, write the marker anywhere but serve's start, take a record or a marker that does not read for none or replace it unread, take a link to nothing for no record, write the record past a marker that does not read or so that it drops or replaces the identity it holds of its data dir, refuse a data dir the record does not name (dataDir set to a new directory on purpose), refuse a record written before B741 over its lock file or its database, let a doctor probe open the database of a data dir the record refuses, open the marker for its sync for writing off Windows or by an open that waits on a named pipe, answer a read of the record that missed an entry its lookup then finds without reading it again, name what stays open but as backlog B813, tell a command run by another user than the service's only to make readable what the service's user may read already, key the refusal note on the data dir alone, or call back a data dir that does not hold the refused identity.** `TestServeKeepsAnIdentityInTheDataDirAndItsRecord`, `TestServeRefusesWhatTheBareMountPointHoldsOnceItsRecordHoldsAnIdentity`, `TestServeRefusesADataDirHoldingAnotherDataDirsIdentity`, `TestServeRefusesARecordThatDoesNotRead`, `TestServeRefusesARecordThatIsALinkToNothing`, `TestServeRefusesAnIdentityThatDoesNotRead`, `TestServeRefusesWhatItCannotRead`, `TestServeTakesUpTheRecordOfAServeBeforeIt`, `TestServeTakesTheIdentityItsMarkerHolds`, `TestAStartWhoseMarkerCannotBeWrittenGoesOnWithoutAnIdentity`, `TestAStartWhoseRecordCannotBeWrittenLeavesItsMarkerToTheNext`, `TestTheMarkerHoldsTheIdentityBeforeTheRecordDoes` (each step of the marker's durability in its order), `TestAMarkerThisUserMayNotWriteIsTakenUp`, `TestTheMarkersSyncWaitsForNoNamedPipe`, `TestAReadOnlyMarkerIsNeverTakenUpOnWindows` (Windows), `TestAMarkerWhoseBarrierFailedIsTakenUpOnceDurable`, `TestADataDirWhoseIdentityDoesNotReadKeepsItsRecordAsItWas`, `TestARecordKeepsItsIdentityWhereTheMarkerCannotBeReadAtItsWrite`, `TestNoWriteOfTheRecordDropsOrReplacesItsIdentity`, `TestTheMarkerIsReadableByWhoeverReadsTheDatabase`, `TestACommandThatOpensTheStoreMakesNoMarker`, `TestARestoreKeepsTheDataDirsIdentity`, `TestADatabaseRemovedOnPurposeKeepsItsDataDirsIdentity`, `TestADataDirMovedOnPurposeKeepsItsIdentity`, `TestADataDirSetToANewDirectoryOnPurposeStarts`, `TestTheCheckDecidesByTheIdentity`, `TestTheRecordReadsOnlyAsOne`, `TestARecordReadThatRacesAWriteReadsAgain`, `TestTheMarkerReadsOnlyAsOne`, `TestEachRefusalSaysWhatItIsAndHowToGoOn`, `TestTheDoctorsChecklistOpensNoStoreInARefusedDataDir`, `TestTheRefusalNoteIsOfOneState`, `TestServeSaysItsRefusalAgainWhenItsCauseChanges` and `TestTheEndOfARefusalCallsBackOnlyTheDataDirHoldingItsIdentity` pin it.

*The gaps.* B651's record named the data dir serve served from, and serve
took the data dir at that path for it wherever it held its database or its
lock file. Three gaps were left. (1) Backlog B813, which stays open. (2)
`server.lock` was evidence too, and the lock is made before the database
opens: a start on the bare mount point before any record was written that
failed between the two left one, as did a database a command made there
before B727, and every start after the volume went took it for the data dir
(`checkServeDataDirRecord` asked an Lstat of each). (3) `fsutil.SamePath`
probes how the folder holding a path compares names now, so with the volume
away a record and a config that differ in case alone read as two data dirs,
and the refusal was skipped (scanner.md's B741 entry).

*The identity.* The record and a marker in the data dir, `data-dir-id.json`,
hold one random id, 16 bytes in lower-case hex (`mintDataDirIdentity`).
Serve writes it once its database is open and its lock file is there
(`recordServeDataDir`): the marker first, staged beside its place, fsynced,
renamed with Windows' retries and no barrier of the rename's own, then
synced where it is, its own bytes and metadata through a handle of its own
and then the data dir, that barrier's failure the write's (`writeDataDirMarker`,
the updater marker's shape; a directory fsync the filesystem cannot make,
EINVAL, ENOTSUP or EOPNOTSUPP, taken as made, and none asked on Windows,
where the marker's own sync, `FlushFileBuffers`, commits its rename to
NTFS's journal: round 1 said the journal kept the rename, which it does only
at its own flush, round 2 below); the record gains the identity only after.
The order is load-bearing: a record holding an identity over a data dir whose
marker a crash took is refused at every start, which a service manager then
loops on; a marker whose record never gained it is taken up by the next start.
The identity is the marker's where the data dir holds one, else the record's
own where it names this data dir, else a new one: never a second one minted
beside one held (until B741 the write rebuilt the record fresh and rewrote it
on any difference, which would drop or remint it). A marker serve cannot write
leaves the record without an identity, said at Warn, so the next start is
judged as before B741 and starts; a record it cannot write leaves the marker
for the next start to take up. Only serve writes the marker: a command that
opens the store makes the data dir and a database, and its data dir gains a
marker at the next serve. Backup does not carry it, so a restore keeps the
marker of the data dir it restores into.

*The check*, still keyed on the record naming the data dir, so that `dataDir`
set on purpose to a new directory, empty or not made yet, is refused nothing
and gains an identity of its own. Of a data dir the record names: a marker of
the record's identity is the data dir served from, whatever else it holds (its
database removed on purpose, its lock file too); a marker of another identity
is refused (`otherIdentity`), and so is one that does not read
(`identityUnreadable`); with no marker, neither file is B651's refusal
(`dataDirNotThere`), and either file under a record holding an identity is
refused (`noIdentity`, gap 2), under a record holding none taken up. A record
that does not read is refused whatever the data dir (`recordUnreadable`): until
B741 it named nothing, and a fresh data dir in the bare mount point followed
from a torn or unreadable record exactly as from none. An error other than an
entry's absence on the way to what the data dir holds is still no refusal:
serve's preparation, its lock and its store answer it.

*A record written before B741* holds no identity, and its first start takes
it up, so the supported reset (`rm bridge.db*`, the lock file kept) still
starts. Gap 2 is closed from the first marker on; what stays open is backlog
B813.

*The words.* Every cause goes through `dataDirGoneError`, its `cause`, so that
serve, bridge doctor and the console's doctor, which share `dataDirCheck`, and
every command `refuseDataDirAway` guards (`dataDirAway` recognises the type,
whatever the cause) refuse each alike, nothing written. Each first sentence
names the data dir as its config gives it and says what it is; only B651's
says it holds neither file, which the others would make false; each ends in
today's recovery advice (`recovery`: set `dataDir` to where a data dir moved
on purpose is now; remove the record for one removed on purpose, or for the
data dir to serve from now), a marker that does not read moved aside first,
and a record or a marker this user may not read made readable first, by
serve's account; a command and bridge doctor, which may run as another user
than the service, are told to run as the user the service runs as, and to
make it readable by that user if it is not (round 2). bridge doctor says that
is not checked, a warn, as B659 says of a data dir it may not inspect.

*The doctor's store probes.* The codec probe behind the ALAC and DSD lines,
sidecar-paths, variants-index and name-collisions, and since round 2 the
player checklist's proof of the library's paths, open the data dir's
`bridge.db` wherever it is there, and a store open migrates what it opens.
B727 left them ungated, since the data dir it refused held no database; a
data dir B741 refuses can hold one, and both doctors migrated a stray 0-byte
`bridge.db` in the bare mount point (red: a whole schema written where the
data-dir line said bridge serve will not start). Where the record refuses the
data dir, whatever the cause (`dataDirAway`, asked as each doctor builds its
report), each probe opens nothing and answers `errStoreOfARefusedDataDir`, so
its line says the store was not read; a database at this version, which no
open migrates, was read and left as it was before, and is not opened now
either.

*The note and the end of a refusal.* The note beside the record keeps the
cause and the identity beside the data dir, so a refusal of the same data dir
for another cause, or under another identity, is said again; a note written
before B741 holds neither and is said again once. `dataDirBack` calls a data
dir back only where it holds, before the preparation, the identity the refusal
was of (`dataDirEvidence`, read before the preparation and the lock, which
make no marker), said in a line of its own, `holds its identity again`; a
refusal whose record held none keeps B727's rule and line. A lock file in the
bare mount point, with the record removed and the volume still away, ends the
refusal as no longer applying, never as the data dir back.

*Not taken.* A mount check: B651's reasons stand. Refusing a start over a
marker or a record serve could not write: the brief's rule that such a write
never refuses a healthy start. Adopting a record that does not read from a
marker that does: the marker at the path may be another volume's. The record
in the data dir, or the identity in bridge.yaml: B651's reasons stand.

*Red first, and the controls.* The tests through serve's real start, both
doctors and bridge scan were written as files and committed red at main's
code (each fails as predicted but B651's two refusals and the case-sensitive
sibling, which pass as controls); the seams (`dataDirRecording`) and the unit
tests came with the fix. Fifteen negative controls, each predicted by name,
each turned its tests red, every file restored. The record is in
`ops/engineering-log.md`, 2026-11-08, B741.

*Round 2: Codex's and the Claude API's reviews of #1441.* Every finding
was real but one.

The player checklist that `bridge doctor` prints on a box with
`output.mpd: on` proves the library's paths to MPD from the indexed
tracks, which it asks for whether MPD answers or not, and its `Tracks`
opened the data dir's database with no regard to the record: a stray
0-byte `bridge.db` in the bare mount point was migrated while the data-dir
line said serve would not start there, and the identity tests, which set
MPD off, never reached it (Codex P1). The probes and the checklist ask one
gate, `doctorStoreGate`, at each call, which answers
`errStoreOfARefusedDataDir`, or `errStoreNotChecked` where this user cannot
read the record or the marker: the probes' words had said serve refuses
a healthy data dir that a group member could not read.

A record that is a link to nothing, as a record kept on the volume with a
link to it beside the config leaves it with the volume away, read as no
record: `fsutil.OpenAsFile` answers the open of such a link with
`ENOENT`, and serve took the data dir it found, made it in the bare mount
point and renamed a fresh record over the link (Codex P2). The record's
absence is its entry's (`os.Lstat`), and a link to nothing is
`errLinkToNothing`, which is no `fs.ErrNotExist`.

The marker's write. A marker that does not read, or cannot be inspected,
at the record's write had serve write the record naming its data dir with
no identity: dataDir set on purpose to a data dir with a torn marker then
started once and was refused at every start after, and a marker an EIO
hid at the write dropped the record's identity, so that the record read as
one written before B741 (backlog B813; the Claude API, Low 1). Such a
marker leaves the record as it was,
and so does every write that would drop or replace the identity the
record holds of its data dir (a marker gone since the check that cannot be
written again, one of another identity): the next start is judged as this
one was. The marker's durability was its writer's alone, so a test saw the
order of the marker and the record and no sync: dropping both left it
green (Codex's test gap, confirmed on a copy of 9527b2a0). Its steps are
seams on the serve instance (`markerDurability`: the staged bytes' sync,
the rename, the marker's own sync in place and its directory's), recorded
in order before the record's write; a failure after the rename leaves the
marker in place and the record without its identity, and the next start
takes the marker up only once its own sync in place has answered. On
Windows `fsutil.SyncParentDir` does nothing, so the rename reached the disk
at NTFS's own flush, and a record on another volume could reach its disk
first (the Claude API, Low 2): the marker's own sync in place opens it for
writing and syncs it, `FlushFileBuffers`, which commits its metadata to the
journal. And the marker was the owner's alone, CreateTemp's 0600 (Low 3):
it is 0644, since it holds no secret. The record stays 0600, as B651 wrote
it: a command run as another user that cannot read it is refused, saying to
run it as the service's user.

Not a defect: the Claude API asked whether a restore keeps the marker, and
whether the read-only commands open a store. A restore writes a snapshot's
files in place and no snapshot carries the marker
(`TestARestoreKeepsTheDataDirsIdentity`, green before and after); `token
list`, `status`, `cert info` and `logs` open none, and every other store
open in cmd/bridge is behind `refuseDataDirAway`: the doctor's checklist
was the one read that opened one. The case-folding finding is scanner.md's
gap-3 entry. Each fix's tests were red first at 9527b2a0, and sixteen
negative controls, each predicted by name, turned their tests red. The
record is in `ops/engineering-log.md`, 2026-11-08, B741 round 2.

*Round 3: the Claude API's review of round 2, Codex's of its PR body, and
the two reviews of round 3's brief.* Three points, each red first but the
first, which is wording.

What this change leaves open is named in public records by its backlog id
alone, B813. Round 1 had written it out, here and in scanner.md's entry,
their long forms, the identity file's header, two test docs, the runbook
and the engineering log, and the refusal of a data dir holding no identity
explained it to the operator in an aside; that refusal says what to do and
no more (`TestEachRefusalSaysWhatItIsAndHowToGoOn` pins the advice, and no
aside in any cause's).

The marker's sync in place opened it for writing on every OS, where only
Windows needs that, its `FlushFileBuffers`: a marker serve may read and not
write (another user's, as where root owns the data dir and a member of its
group serves it, or an immutable one) was never synced, so its identity
was never taken up, every start writing the record without it (red:
`TestAMarkerThisUserMayNotWriteIsTakenUp`, a 0444 marker under no record
and under a record written before B741, its sync's open answering EACCES).
Off Windows the open is `fsutil.OpenAsFile`'s, for reading, which syncs,
and refuses a named pipe at once where a plain open for reading would wait
for a writer and hold serve's start (`TestTheMarkersSyncWaitsForNoNamedPipe`);
on Windows it stays for writing, so a read-only marker there, its attribute
or an ACL, is still never taken up
(`TestAReadOnlyMarkerIsNeverTakenUpOnWindows`, CI's Windows leg).

A read of the record that missed, and whose lookup then found an entry,
answered at once: a regular file with the miss's ENOENT, a link with
`errLinkToNothing`, though the record may have just been written there
(serve's first, beside bridge doctor or a command) or a link's target just
mounted, so the doctor or the command refused the data dir for a record
that does not read. The entry is read again, once (`readAgain`), and where
that read misses too, looked up once more: no record only where no entry
is left, `errLinkToNothing` only where a link still is (red:
`TestARecordReadThatRacesAWriteReadsAgain`, through steps a parameter of
`readDataDirRecordWith` takes, never a package variable parallel runs
race on). Five negative controls, each predicted by name, turned their
tests red. The record is in `ops/engineering-log.md`, 2026-11-08, B741
round 3.

## B749 — the embedded node's diagnostic-log uploads and its name (2026-11-09)

- **The embedded Tailscale node (tsnet mode) uploads no diagnostic logs unless `tailscale.uploadDiagnosticLogs` is true, keeps the name a registered node has, and a tailnet that requires the logs is said in the bridge's words, at a start and while the node runs, and a stop that gives up on a start which allowed the uploads turns them off for the process** (2026-11-09, backlog B749 part 3, and its rounds 2 to 5; 2026-11-21, backlog B830): every path that builds a node (serve, `bridge tsnet auth` and `status`, each after its mode gate) builds it through `tsnet.NewServer`, which sets `TS_NO_LOGS_NO_SUPPORT=true` through envknob unless the key is true, over whatever the process wrote there, unread, on the caller's goroutine before anything starts the node (`applyUploadPolicy`), leaves the environment as it is where the key is true, reading what it holds as Tailscale does (a true holds the uploads off, a false holds nothing, one written over an inherited true included), and refuses an inherited value `strconv.ParseBool` refuses, naming the variable and not its value (`tsnet.ErrNoLogsEnvUnreadable`), and, with the key true and nothing set, a value written in the process since that it refuses, in words that blame the process and never its launch environment (`tsnet.ErrNoLogsEnvWrittenUnreadable`); once the policy has set the variable, every later `NewServer` sets it again before anything reads it, until the process exits, so a node a process builds after one it built without the key (the menu's "Start now", and bridge init's start, run serve in their own process) starts with the uploads off whatever its config says, and the setting applies at a process restart; the policy reads what the process inherited once, at its first application whatever the config says (`policyRecord`), and its status (`Server.Uploads`, read live) tells four reasons apart, each in words of its own and in this order (`Uploads.HeldOff`): the launch environment held the variable, this process turned the uploads off earlier (quit the bridge, its menu included, and launch it again, or restart its service), a stop gave up on a start that allowed them (the next clause: a new launch turns them back on), or something else in it did (a new launch may restore them), which a tailnet's refusal says and the console's tile shows on a line of its own (`UploadsHeldOff`) whatever the tailnet says; a stop of serve's tailnet side whose wait for its goroutine runs out hands the node the start it gave up on before it closes the node (`tsnetNode.AbandonStart`), and the node decides (`tsnet.Server.AbandonStart`): where the config allows the uploads and a start is in flight whose call to upstream's start has not returned (the start wrapper's record, `startUpstream`), it turns them off for the process as upstream's own setter does, logtail's process-wide switch (`logtail.Disable`, through a seam no test process turns for real, `tsnet.SetLogtailDisableForTest`, each suite's TestMain failing on a call no case stood in for) and the variable true, a latch of its own (`policyRecord.abandoned`, `Uploads.AbandonedOff`, read live by every node and set again by every later `NewServer`), so that no new upload starts after it, and one already under way may finish within the 45 seconds logtail gives an upload (backlog B830); a mode-refused command and `tsnet logout` leave the environment alone; the key is process-restart-bound (the console's `tailscaleUploadDiagnosticLogs`, class D in `ops/settings-apply-semantics.md`), and `compose.yaml` forwards its variable empty where it is unset, which the load takes for no override (`TestAnEmptyVariableLeavesTheFilesConsent`). The node's name is `tailscale.hostname`, else what the state says at each start, read read-only through upstream's keys and types, never its store constructor (`readNodeState`: the current profile, listed among the known profiles, its prefs carrying a node ID): a registered node keeps its persisted hostname, a node not registered (no file, `{}`, an authentication that never finished) is `tsnet.DefaultHostname` (`1-bit-bridge`), a state file that holds nothing refuses the start (B828, the next bullet), and a state that does not read keeps the library name with one line naming no path. A start the tailnet refuses for the logs (upstream's "tailnet requires logging to be enabled", the one substring matched, pinned to the resolved module source) ends in `tsnet.LogsRequiredError`, kept as the wrapper's last start error under `lifecycleMu`, and the console's tile says it in LastError, from a running node's health too (`Server.LogsRequired`), naming `TS_NO_LOGS_NO_SUPPORT` where an inherited true holds the uploads off; `tsnet.Config.BeforeStart` (`tsnetBeforeStart`, nil in production) is the seam just before the upstream start the tests read the environment and the name through. **Don't set the variable before a path's mode gate, from a refused command or `logout`, or once anything has started the node; let an absent key or an inherited false turn the uploads on, or the bridge turn them on itself; hand the variable back, or unset it, in a process that has set it, or read it in a later `NewServer` before setting it again, read a true something else set as the launch environment's, or a false written over an inherited true as holding the uploads off, refuse a node without the key over a value written in the process, blame the launch environment for a value written in the process, set the variable before reading what the process inherited, give Compose's forwarding of the key's variable a default other than empty, or advise a restart of serve in its process, or a bare restart, for a change of the key; count a node registered by the state file's existence, open the state through upstream's store constructor, or write, create or lock it; derive a new node's name from the library, the host, its user or a path; match the refusal on more than that substring, or show upstream's tailscaled advice; turn the uploads off for a stop whose goroutine ended in time, a start whose call to upstream's start had returned or a node whose config never allowed them, or decide that in `tsnetFront.stop`; turn logtail's switch for real in a test process; say more of an upload already under way than that it may finish within logtail's bound; or set the hook in production.** `TestTheUploadPolicyByKeyAndInheritedValue`, `TestEveryPathAppliesTheUploadPolicyBeforeTheUpstreamStart`, `TestTheCommandsThatBuildNoNodeLeaveTheEnvironmentAlone`, `TestTheNodesNameOnEveryStart`, `TestTheTileSaysWhatATailnetThatRequiresLogsNeeds`, `TestAServeRunAgainInTheSameProcessKeepsTheUploadsOff`, `TestTheTileSaysWhatHoldsTheUploadsOff`, `TestTheTileReadsWhatHoldsTheUploadsOffWhenItAsks`, `TestAStopThatRunsOutOfGraceHandsTheNodeItsStart`, `TestAStopWhoseGoroutineEndedInTimeHandsTheNodeNoStart`, `TestAServeWhoseTsnetStartStalledPastItsStopTurnsTheUploadsOff`, and internal/tsnet's `TestTheNodeNameIsTheRegisteredOneOrTheDefault`, `TestAStopThatGivesUpOnAStartThatAllowedTheUploadsTurnsThemOff`, `TestAStopThatFindsNoStalledStartWhichAllowedTheUploadsTurnsNothingOff`, `TestOnceThisProcessTurnsTheUploadsOffTheyStayOff`, `TestTheStateReaderWritesNothing`, `TestARefusedStartSaysWhatTheTailnetRequires` and `TestTheLogsRequirementIsUpstreamsWords` pin it; `scripts/tsnet-uploads/evidence.py` is the evidence from a production binary, confined by port and not by address, an upgraded install included. → History-rules-cli-serve.md

*What uploaded.* tailscale.com v1.104.2's `tsnet.Server.Start` runs
`startLogger` outside a test binary: it writes `tailscaled.log.conf` and a
filch buffer in the state dir and builds a logtail logger whose transport
(`logpolicy.NewLogtailTransport(logtail.DefaultHost, …)`) is the no-op one
only where `envknob.NoLogsNoSupport()`, which reads `TS_NO_LOGS_NO_SUPPORT`
through `os.Getenv`, answers true as the transport is built (v1.104.5's
logpolicy/logpolicy.go, 894 to 897; until backlog B830 this said "while" it
reads true, "live", which reads as a check at each upload: a true set later
stops no transport already built). Network flow logs (`feature/netlog`, linked into the
bridge) run only while it is false, and `hostinfo.New` tells the
coordination server which it is. The bridge never set the variable, so every
tsnet-mode bridge uploaded its node's logs to `log.tailscale.com`; and it
named its node after the library, so a library rename renamed the node, its
MagicDNS name and its certificate's, which paired apps hold.

*The policy.* `tsnet.NewServer` applies it (`applyUploadPolicy`), so no path
that builds a node can skip it: serve's tsnet case, `bridge tsnet auth` and
`status` build through `newTsnetServer` after their mode gates, on the
caller's goroutine and before anything starts the node. With the key absent
or false it sets the variable true through `envknob.SetNoLogsNoSupport`,
upstream's own setter; with the key true it leaves the environment as
inherited, so an inherited true still holds the uploads off and an inherited
false alone never turns them on. An inherited value `strconv.ParseBool`
refuses is refused before any node is built (`ErrNoLogsEnvUnreadable`, the
variable named and its value not), where every reader of it in Tailscale's
code would end the process (`envknob.Bool`'s `log.Fatalf`); an empty value
is unset, as envknob reads it.
envknob's comment asks for `Setenv` before goroutines start
because of its registered knobs' caches; this variable is not one, and every
reader asks `os.Getenv`, so serve's earlier goroutines (the scanner, the
enricher), which run no Tailscale code, race nothing. What the policy found
(`Uploads{Allowed, EnvOff}`) is kept for the refusal's words. A
mode-refused command and `tsnet logout` build no node and leave the
environment alone. The key is the console's `tailscaleUploadDiagnosticLogs`,
class D in `ops/settings-apply-semantics.md`: the variable is the process's,
and upstream picks the node's log transport as the node starts. In Docker,
`compose.yaml` forwards the key's variable as
`${BRIDGE_TAILSCALE_UPLOAD_DIAGNOSTIC_LOGS:-}` (round 4), so a container
whose `.env` leaves it out gets it set and empty, which the load takes for
no override, as it takes every empty variable, and `bridge.yaml`'s value
stands; `TestAnEmptyVariableLeavesTheFilesConsent` pins that for a true and
a false (round 5, the Claude API's review of round 4).
A process can build a node again after one it built (round 2, from the
Claude API's question on #1445 whether anything starts the bridge again
with the variable this process set: nothing does; every child process serve
starts is a tool or `serve --validate-config`, which builds no node, and a
restart is the service manager's, from the unit's environment). The menu's
"Start now" runs serve in its own process and again after a stop, as bridge
init's start can before it. Round 2 handed the inherited value back to a
later node whose config allowed the uploads; round 3 took that out on Codex's
two P2s on #1445's round 2, one on the hand-back itself, the other that
upstream's own true, which the coordination server's `DisableLogTail` message
writes beside a `logtail.Disable` that lasts the process, was taken for the
policy's and undone. Once the policy has set the variable, every later
`NewServer` sets it again through envknob before it reads it, until the
process exits (round 4, the Claude API's review of round 3: round 3 only
refrained from unsetting it, so a false written in the process after the
policy's true let a later allowing node start with the uploads on, and a
value that does not read as a boolean made that node's `NewServer` refuse,
blaming the launch environment; the variable is set again only there, so
between such a write and the next `NewServer` it reads as the write left
it), so a later node whose config allows the uploads starts with them off,
and the setting applies at a process restart: quit the
bridge, its menu included, and launch it again, or restart its service. The
design consult chose this over tracking every node until its teardown, which
each early return of serve between the node's construction and its shutdown
defer would have had to release. Before the policy has set the variable, a
value written in the process since its launch is read as Tailscale reads it
(round 5, the Claude API's review of round 4 and the two reviews of round
5's brief): without the key the policy sets the variable over it unread,
once it has read and parsed what the process inherited, so an inherited
value it refuses still leaves the environment as it was; with the key a
true holds the uploads off, the launch environment's (`EnvOff`) only where
that held a true too and otherwise something else's (`OtherOff`), a false
lets the node upload, a false written over an inherited true included, and
a value that does not read as a boolean is refused before any node is built
(`ErrNoLogsEnvWrittenUnreadable`), in words that blame the process and never
its launch environment, since Tailscale's code would end the process on it.
Round 4 parsed that value before either branch, so a node without the key
was refused over it and a node with the key was refused in the launch
environment's words, and it took a false written over an inherited true for
the launch environment's hold. The policy reads what the process inherited
once, at its first application whatever the config says (`policyRecord`), and
its status (`Server.Uploads`, read live, so a `DisableLogTail` that comes
while a node runs shows) tells three reasons apart, all in `Off()`: the
launch environment held the variable (`EnvOff`: remove it, then launch
again); this process turned the uploads off earlier (`LatchedOff`: the
setting applies at the next launch, never at a restart of serve in its
process, which the menu's Start now and init's start make); something else in
it did (`OtherOff`: a new launch may restore them, with no promise that the
coordination server will not turn them off again). `Uploads.HeldOff` says
each in its own words, which a tailnet's refusal carries and the console's
tile shows on a line of its own (`admin.TailscaleStatus.UploadsHeldOff`),
for a node the tailnet accepted, whose badge, backend state and endpoints
stay as they are, as for one it refused; round 4 pins that the status is
read when it is asked for, on a node built before upstream's setter runs.
A fourth reason came with backlog B830 (*The abandoned start*, below).
`ForgetUploadPolicyForTest` starts a test case as a process that has built
no node; a test that builds one without the helpers leaves the record to
the next (round 2's control R05b).

*The abandoned start* (backlog B830, 2026-11-21). tailscale.com v1.104.5's
`tsnet.Server.Start` runs `start` once (tsnet/tsnet.go, 565 to 569 and 718
to 723), whose first step after the state dir is `startLogger` (884; 1100 to
1138: the logtail logger, its transport built by
`logpolicy.NewLogtailTransport`), before the network monitor, the engine,
the store and the backend; none of it takes a context. The transport is
chosen as it is built (logpolicy/logpolicy.go, 894 to 897: the no-op one
only where `TS_NO_LOGS_NO_SUPPORT` reads true then), so the variable set
later does not stop it. serve's stop of its tailnet side waits for the
goroutine that starts the node until its grace runs out, then closes the
wrapper, whose Close cancels a start it has not published and returns: a
start that allowed the uploads and stalled past `startLogger` could upload
after serve said the bridge stopped, and while a later node whose config
withdrew the consent runs. It was consented when it began, so this was never
an upload without consent; it outlived the withdrawal. The start wrapper now
records when its call to upstream's start returns (`startUpstream`), and
`tsnetFront.stop` hands the node the start it gave up on
(`tsnetNode.AbandonStart`) where its wait for the goroutine ran out, before
it closes the node, and decides nothing of it: `f.done` closes once the whole
goroutine and its HTTP/3 Serves have ended, so the wait can also run out on
a listener or an HTTP/3 teardown after a start that completed, which the
node then leaves alone. `tsnet.Server.AbandonStart` acts only where the
config allows the uploads and a start is in flight whose call to upstream's
start has not returned (not yet made included: a start held before it, in
a hung read of the state dir, would still make it), and does as upstream's
own setter does for the coordination server's DisableLogTail message
(control/controlclient/direct.go, 1403 to 1406): `logtail.Disable`
(logtail/logtail.go, 735 to 738), which the uploader asks before each upload (532)
and each write asks before it buffers (768), and `envknob.SetNoLogsNoSupport`
(envknob/envknob.go, 499 to 501), which also governs the network flow logs a
tailnet can ask for (feature/netlog/netlog.go, 76). So after such a stop no
new upload starts; one already past that check finishes through
`httpc.Do` (671), bounded by its 45 seconds (634 to 636), and nothing here
cancels or joins it, so the words claim no more. A narrower way was read and
left: `(*logtail.Logger).SetEnabled` (740 to 747) stops one logger, but the
node keeps its logger in an unexported field (tsnet.go, 355) that `start`
writes, reachable only through `LogtailWriter` (761 to 767), whose read of
the field races the stalled start that is writing it. The abandonment is a
flag of its own in the policy's record (`policyRecord.abandoned`, which
`ForgetUploadPolicyForTest` forgets), read live by every node's `Uploads`
(`AbandonedOff`, in `Off`), the stopped one, one built before it and every
later one, and every later `NewServer` that allows the uploads sets the
variable again, over a false written since, so none reads `Allowed` with
nothing held off; `HeldOff` says it after the launch environment and this
process's latch and before anything else, in words that read both on the
console's tile and after "tailscale.uploadDiagnosticLogs is true, but " in
`LogsRequiredError.Error`, ending with the relaunch words, and the
abandonment's line on serve's output says the same claim. `internal/admin`
passes the words through unchanged (`TailscaleStatus.UploadsHeldOff`, from
cmd/bridge's `tsnetAdminStatus`). Under `testenv.InTest` `startLogger`
returns at once (1101 to 1103), so no test sees a logger, and the switch
lasts the process: the tests hold the wrapper's call to upstream's start
unreturned (`fakeNode.start`) and read the decision through a stand-in for
the switch (`tsnet.SetLogtailDisableForTest`), which each suite's TestMain
puts in place for the whole binary, failing it on a call no case stood in
for. The record is in `ops/engineering-log/`, 2026-11-21, under B830; B829
stays open, its case taken out for not keeping to loopback (*The name*,
below).

*The name.* An explicit `tailscale.hostname` wins. Otherwise each start
reads the state read-only (`readNodeState`): `<StateDir>/tailscaled.state`
opened through `fsutil.OpenAsFile` (a named pipe or a directory refused at
once) and read to 16 MiB and one byte at most, nothing past them read (a
larger file is a state that does not read, unless all that was read is white
space, which refuses the start as a file that holds nothing: B828's round 2),
never through upstream's store constructor, which writes `{}` over a missing
file; the JSON object of state
keys upstream's file store keeps; the profile key under
`ipn.CurrentProfileStateKey`; that key listed among the profiles under
`ipn.KnownProfilesStateKey`, since upstream's start takes an unlisted one
for none (`profileManager.findProfileByKey`); and its prefs through
`ipn.PrefsFromBytes`, with a Persist whose attestation key takes any JSON and
keeps none of it (`ignoredAttestationKey`, the shape of upstream's own
fallback, a pointer, which encoding/json follows into the interface; a
non-pointer value there is an unmarshal error). Registered is a node ID in
those prefs, and the name is then their `Hostname`, which tsnet writes from
the name every start passes it. Not registered, so `tsnet.DefaultHostname`
(`1-bit-bridge`): no file; `{}`; a machine key alone (an
abandoned authentication, or a first start that failed); a profile with no
node ID; one a logout deleted; one not listed. A state that is there and does
not read (it cannot be opened, it does not parse, a registered profile names
no hostname) is taken for neither: the start keeps the library name earlier
versions gave every node and says so in one Warn line naming no path.
An empty file was a node not registered here until backlog B828: Tailscale's
start refuses it, so it refuses the start (B828's section).
`hasPersistedTsnetState`, the file's existence, is gone, and the
interactive-auth warning asks the reading too. After `bridge tsnet logout`
the state is gone and the next node is new. A backup does not carry the
state (`backup.Snapshot` copies the database, the tokens, the TLS pair,
bridge.yaml, the console account, the harvest state, and the player's
identity, its ID floor and its DSD state, never `<dataDir>/tailscale`, and a
restore writes only what the snapshot holds), so a restore leaves the node
on that box as it was, its name included, and on a box without the state
the node is new; the brief's "the restored profile's name" assumed
otherwise. Upstream's start takes the key the reading takes, on every OS:
tsnet passes `controlclient.LocalBackendStartKeyOSNeutral`, which
`ipnlocal.NewLocalBackend` turns into an empty OS for
`newProfileManagerWithGOOS`, so `readAutoStartKey` takes
`ipn.CurrentProfileStateKey` on Windows too. Until round 2 this said that
Windows starts from `ipn.ServerModeStartKey`, from `readAutoStartKey` read
without tsnet's flag (a review of #1445). What stays open of the reading is
backlog B829; B828, the empty file, is closed (B828's section). A case that
registered a node through upstream's own start, against an in-process
control server, was taken out (2026-11-21, round 2 of B830's bundle):
that start's `hostinfo.New` reads `cloudenv.Get` with no test guard
(v1.104.5's hostinfo/hostinfo.go:66, from ipn/ipnlocal/local.go:3120),
which on a Linux guest whose DMI names Hyper-V, Azure or an old GCE machine
can send an HTTP PUT to the link-local metadata address
(util/cloudenv/cloudenv.go, 139 to 164 and 178 to 202), so the case could
contact the metadata service and did not keep to loopback.

*The refusal.* Upstream refuses a node with the variable set on a tailnet
carrying `nodecap.DataPlaneAuditLogs` (ipnlocal's local.go, about line
2048): `WantRunning` false, the local-log health warning ("The local log is
misconfigured: …" in `Status.Health`, once the tracker's built-in warnables
update), and `tsnet.Up`'s error, `tsnet.Up: backend: tailnet requires logging
to be enabled. Remove --no-logs-no-support from tailscaled command line.`, at
a start or while the node runs. The match is that substring alone
(`logsRequiredText`), pinned to the resolved module source by
`TestTheLogsRequirementIsUpstreamsWords`, which asks `go list -m -f
{{.Dir}} tailscale.com` (it reads go.mod and the module cache, so it works
with GOPROXY=off) and reads ipn/ipnlocal/local.go; a literal copied into a
test could not fail on a bump. A start whose error carries it ends in
`LogsRequiredError`, kept under `lifecycleMu` as the last start error
(`LastStartError`, cleared by a start that succeeds); `tsnetAdminStatus`
puts its words in LastError, since `Status` has no node to ask after a
refused start, and reads a running node's health through
`Server.LogsRequired`, beside the Stopped backend state the status reports.
The words: the tailnet requires Tailscale's logs and the node runs on it only
with their uploads on; set the key (Settings, Networking, or bridge.yaml) and
restart, after which the node uploads Tailscale's diagnostic logs; also
remove an inherited `TS_NO_LOGS_NO_SUPPORT=true` where it holds them off;
the bridge never turns them on itself. A fourth case covers uploads turned
off after the start with the key true and nothing inherited (the
coordination server's `DisableLogTail` debug message can).

*The seam.* `tsnet.Config.BeforeStart` runs on the upstream server just
before its Start, and an error from it ends the start there, the server
closed unstarted; nil in production, `tsnetBeforeStart` in cmd/bridge, so the
tests read the environment and the name each of the three paths hands
upstream and stop it before anything reaches the network. Serve is driven
through runServe itself: its node is built in runServe and started on the
tailnet goroutine runServe starts, so no narrower function does both.

*Evidence from a production binary.* No go test can see an upload:
`startLogger` returns at once under `testenv.InTest`. The
`scripts/tsnet-uploads/evidence.py` script runs a release-shaped binary
(CGO_ENABLED=0, the release tags, -trimpath), each run a throwaway install
made for it, in three arms: the key true; the key absent; the key true with
`TS_NO_LOGS_NO_SUPPORT=true` inherited. An unprivileged network namespace,
which would confine by address, is refused on legion0
(`kernel.apparmor_restrict_unprivileged_userns=1`: `unshare -rn` fails
writing uid_map), a user unit's `PrivateNetwork=yes` is not applied there
(the unit kept the host's network namespace), and a cgroup connect hook
needs CAP_BPF and CAP_NET_ADMIN. So the script confines the bridge by port,
not by address: Landlock (ABI 4 or later) lets it connect TCP sockets to the
proxy's port number alone, at any address, its network rule naming a port
and never an address, and seccomp refuses every IPv4 and IPv6 socket but
plain TCP (MPTCP refused, so Go falls back to TCP) and io_uring; HTTP and
HTTPS go through a proxy on 127.0.0.1 that records every request it receives
and refuses every one, and the verdict rests on that record. A connection to
the proxy's port number at another address is not prevented, and would not
be recorded. `TS_DEBUG_ALWAYS_USE_DERP=1` keeps the node from binding UDP,
and `GODEBUG=netdns=go` keeps lookups in Go's resolver. Before any run the
script checks the confinement inside and out (since round 2; round 1 took
any refusal): inside, another port with a listener, on 127.0.0.1 and on ::1,
is refused with Landlock's EACCES, every socket but plain TCP with the
filter's EPERM, and the proxy's port at ::1, where nothing listens, with the
kernel's ECONNREFUSED, never EACCES; outside, the same connections are made
and the UDP sockets created. A copy with Landlock not enforced, or with the
filter not installed, fails the check and runs no bridge. With
`--previous`, an earlier build, the script checks an upgraded install: the
earlier build's setup on a fresh install must ask for `log.tailscale.com`
and leave a non-empty `tailscaled.log*.txt` in the state dir, the earlier
build run again on a copy of that data dir must ask again (the positive
control on that state), and this build on the data dir itself, without the
key, must not ask in its whole window; every check of this build's runs is
over its runs alone. Round 2, on 2664276c with main's 71f707ab as the earlier
build, three rounds of 60 s windows: the key true, `CONNECT
log.tailscale.com:443` first at 2.23 to 2.30 s, two a window; the key absent,
its second start and the inherited true, none; the earlier build asked at
2.22 s and left 22,304 bytes of buffer, asked again at 0.11 s on the copy,
and this build on its data dir never asked in 60 s, leaving 92 bytes; the
coordination server's CONNECTs came in every run (25 to 27 a window); every
start of this build named the node `1-bit-bridge`. Round 1 (891f82d6) saw the
same for the three arms, and main's binary (9d59c8f6) asked for the log host
at 2.29 s, and at 0.08 s at its second start, named the node after the
library, and refused the key at load.

*Red first, and the controls.* Against main's behaviour (a copy of
9d59c8f6 with the new tests and a names-only shim: the seam, the names,
main's answers), 16 of the 21 new tests were red; the other five are the
seam's own test, the two pins of upstream, the clearing of the last start
error and the no-node commands' environment, which main meets by doing
nothing, and which controls turn red. 23 negative controls, each predicted
by name before it ran, were red where predicted (one, the library's name
restored, also on the unreadable state's line). Round 2's node built again
in one process was red first, with a names-only shim, on five rows of
internal/tsnet's later-node table and two of cmd/bridge's serve run twice;
its seven controls (R01 to R06 and R05b), each predicted, were red where
predicted but for the two the record names (R02 one row more; R05 green, and
its re-prediction R05b red). Round 3 rewrote both tests for the latch, as
`TestOnceThisProcessTurnsTheUploadsOffTheyStayOff` (each inherited value,
unset, false, true and 1, through no then yes, yes then no then yes, and no
then no, read through `strconv.ParseBool`, with controls and upstream's
setter before a node with the key, and before one without and one with it)
and `TestAServeRunAgainInTheSameProcessKeepsTheUploadsOff`, beside the tile's
`TestTheTileSaysWhatHoldsTheUploadsOff` and internal/admin's
`TestTheTailscaleTileShowsWhatHoldsTheUploadsOff`. On round 2's code, under
a names-only shim, they were red where a later allowing node was handed the
inherited value back (four rows of each matrix), on every reason and on the
words; seven controls (L01 to L07), each predicted, were red where predicted.
Round 4's latch row for a false written after the policy's true, flipped to
the uploads off, and its new row for a value written there that does not
read as a boolean were red on round 3's code. The tests read the variable
right after `NewServer` as well as at the upstream start, through
`strconv.ParseBool` wherever they read the upload state, exact text only
where they check the environment is preserved: a policy that writes `1`
where it writes `true`, which Tailscale reads alike, reddened 13 rows of
round 3's tests and none of round 4's. Three controls (M01 to M03), each
predicted, were red where predicted: the setter alone reverted reddens the
false row on its reads right after `NewServer` and at its upstream start,
and the unreadable row on its refusal, a status kept from the node's
construction reddens the live-read cases, and the setter placed after the
parse reddens the unreadable row alone. Round 5's rows were red on round 4's
code where they change what it did: a node without the key over an
unreadable value written in the process (refused), a node with the key over
one, inherited unset and true (the launch environment's refusal), and a
false written over an inherited true (held off by the launch environment);
its pins (a first node without the key with nothing inherited, `EnvOff`
false; a false written over an unset value; a 0 and a 1 written over an
inherited false) were green there. Nine controls (R01 to R07, N01, N02),
each predicted, came out as predicted: each of the policy's readings and
orders put back as round 4 had it, or made in a wrong order, reddens the
rows it changes, the refusal taken for the launch environment's or for
`OtherOff` reddens the two rows with the key, and a loader that reads an
empty variable as false reddens `TestAnEmptyVariableLeavesTheFilesConsent`,
while its check of an empty value alone dropped stays green, the parse
refusing the value. The record is in `ops/engineering-log.md`, 2026-11-09,
B749 part 3 and its rounds 2 to 5.

## B653 — each snapshot is verified, its verdicts kept with it and shown; the prune keeps what recovery needs (2026-11-09)

- **A snapshot records each captured file's size and SHA-256 in its manifest (`baselines`, the database's read once `VACUUM INTO` has written it) and publishes it with its verification record already `PENDING`; a verification (`backup.VerifySnapshot`) never replaces a baseline and records two verdicts, the database's (`databaseState`: its baseline; a regular file with no `-wal`, `-shm` or `-journal` beside it, of any kind, both asked before SQLite opens; then a read-only open of that same file on a connection of its own, `mode=ro&immutable=1` through modernc's read-only VFS over a filesystem that serves that one file, never `manifest.OpenStore`; `quick_check` answering exactly one `ok`, or with `--full` `integrity_check` and `foreign_key_check`; a `user_version` the ladder reaches, with the tables and columns `manifest.RequiredSchema` says that version holds; the bundle's entries unchanged after the close) and the other files' (`filesState`: there, a regular file, its size and SHA-256), each `PENDING`, `VERIFIED`, `FAILED` or `INCOMPLETE` with reason codes from `backup.Reasons`, which name no path; every reader takes `readVerdict`, which reads a manifest with neither, one written before verification, as `UNVERIFIED` (`no-baseline`; `--verify` checks its files' presence and records nothing), a `PENDING` by its owner (the kernel's lock on `.verification.lock` in the snapshot, which its capture takes right after it makes the folder, or a claim under the backups folder's lock, and holds until its verification ends, and which a dead process lets go): as one under way while the owner holds it, however old, and as `INCOMPLETE` (`interrupted`) at once once it is gone, and a `PENDING` with no owner lock to ask, written before owners were kept, by its age, past `PendingBound` `INCOMPLETE`; and a `VERIFIED` beside its veto, in the bundle or beside it in the backups folder, as `INCOMPLETE` (`unsynced`); and the record names the folder it was written for (`snapshot`), a reader reading one of another folder, a manifest copied there, as `UNVERIFIED` (`other-snapshot`)** (2026-11-09, backlog B653 PR 1; its second round for the owner, its third for the folder). **Don't open a snapshot's database through `manifest.OpenStore`, without `immutable=1` or beside a sidecar, replace a baseline with what a check found, read a stale `PENDING` as under way, or one whose owner is gone however young, say that `quick_check` checks an index against its table or a foreign key (only `--full` does), or take a record written for another folder for this one's.** `TestADamagedDatabasePageFails`, `TestACheckThatAnswersAnythingButOkFails`, `TestAFileWithOneByteChangedFailsTheFilesVerdict`, `TestABundleThatChangesWhileItIsCheckedFails`, `TestASidecarBesideTheDatabaseFailsBeforeSQLiteOpens`, `TestALinkInTheBundleFailsBeforeSQLiteOpens`, `TestVerifyingAWALHeaderDatabaseTwiceCreatesNoFile`, `TestTheDatabaseMustBeASchemaThisBridgeKnows`, `TestTheFullCheckEvaluatesTheExpressionIndexes`, `TestALegacyManifestReadsUnverified`, `TestAStalePendingReadsIncompleteAndAYoungOneSurvivesAPrune`, `TestADeadCaptureIsPrunedAndALiveOneIsKept` and `TestARecordCopiedIntoAnotherFolderReadsUnverified` pin it. → History-rules-cli-serve.md

- **…and every verification, `bridge backup --verify`, the startup pass's claim and the prune with its orphan sweep take one lock, `.backups.lock` in the backups folder where it resolves (`resolveSnapshotIn`, `resolveDir`: `.` in a snapshot, a relative path, a link to a snapshot and a backups folder reached through a link all name one folder, compared by `os.SameFile`; a snapshot outside the install's backups folder is refused, `ErrOutsideBackups`, and `--verify` loads the install's config to know it, exit 2), in every process (`fsutil.OpenLockFile`, `fsutil.TryLock`, taken behind this process's one holder of the folder, `folderTokens`): a verification from before it reads the manifest until its verdict is written and its prune has run, behind this process's one verification at a time, waiting for the lock within `AutoLockWait` (`VerifyCmdLockWait` for `--verify`) and then answering `ErrBackupsBusy`; the prune tried once, a round that finds it held skipped (`PruneResult.Skipped`, `SkippedFor`); and where the try is answered as no lock granted (`fsutil.KeepsNoLocks`, ENOLCK included), nothing protected runs: a verification answers `ErrBackupsUnlocked` and writes nothing, a prune and its sweep are skipped, a claim is refused; a verdict merges into the record under it (`mergeVerdict`: an `INCOMPLETE` replaces only a `PENDING` or an `INCOMPLETE`, and a database `VERIFIED` no completed check of a higher level) and is renamed into place through `atomicwrite.RenameWithRetryUnsyncedCtx`, which asks before every attempt whether the write was given up, behind a veto (`.verdict-unsynced`) wherever the record it replaces or the one it writes holds a `VERIFIED`, in the bundle or, where the bundle takes no file, beside it in the backups folder (`rootVetoPath`), kept where its owner cannot be given, and removed only once the folder's sync (`fsutil.SyncParentDir`) has answered, and only where a check that ended earns it (`earnsClear`: never for an `INCOMPLETE`, a stop's, a deadline's or a panic's; where what it found replaced both verdicts; or, where no veto stood before the verification began, over a `VERIFIED` carried over that it matched with one), each removal checking its write's and hold's give-up immediately before the call (`publishVerdict`'s `publication`, the unchanged record's after its veto lookup); these checks and calls have no atomic admission: a give-up between check and call still lets that operation run, and a removal or rename attempt already begun finishes after the give-up; removal of the last effective veto exposes what the completed check found and the write made durable, so a veto a failed write left stays over a `VERIFIED` a later verification carries over: a check of a snapshot whose record holds a `VERIFIED` puts its veto in place and syncs its folder before the check begins (`setAside`), and where none can be had durably checks nothing and writes nothing (`ErrRecheckRefused`), each veto creation attempt (bundle then root) and cleanup removal checking its step's and hold's give-up immediately before the call, including when its step registered after abandonment; a veto creation or removal that passed its check may finish after the give-up, and successful removal of the last effective veto restores the earlier check's record as it stood before the recheck, while another veto or a failed removal keeps the conservative reading, and where no directory can be synced at all (`fsutil.SyncsParentDir` false: Windows) runs its check without a prior veto and records no new verdict (`ErrRecheckNotRecorded`), but a completed FAILED component previously VERIFIED puts `putVeto` in place before read-back even beside an INCOMPLETE component; each attempt checks the step and hold before any filesystem call, and the cache stamp separately checks give-up; a successful veto with a skipped stamp is reported as vetoed with the console cache possibly stale until expiry or a folder change; an INCOMPLETE component disproves nothing; a veto there is not crash-durable, and if both attempts fail the error says it could not be vetoed; give-up before every location was tried instead says the veto could not be confirmed, and either skips its prune, with a later process still able to trust the stale VERIFIED; `abandonPending` writes nothing over a VERIFIED there; a recheck that recorded nothing, there or refused, is followed by no prune (`Result.PruneSkipped`, the reporters saying why); and any other write of a `VERIFIED` with no veto to be had writes nothing; its making and an ordinary write each move the backups folder's modification time (`stampChange`) while the step and hold permit the stamp; the recovery INCOMPLETE registered after refused publication admission stamps while its own fresh step permits it, with the hold still guarding every veto operation; a skipped stamp is a cache warning, never by itself a durability failure, and is reported separately from veto presence, and the console can retain its cached reading until expiry or a folder change; where no directory can be synced (Windows) the write is atomic and not known to be durable; every step of a verification that can wait on a filesystem (its paths' resolution, the lock's open and wait, every read of the manifest, the check, the write, the prune, the read-back) runs on one worker, which holds the slot, the lock and the snapshot's ownership until it ends; its caller answers within `StopWriteBound` of a stop, or of its own bound past its lock wait and its deadline, the abandoned worker keeping its hold until it ends and letting go at once a lock it takes after the stop, and every step under the lock, a verification's, the write of `INCOMPLETE` for one stopped before it began (`abandonPending`), a claim's (`backup.Claim`) and a prune's (`PruneContext`, on a goroutine of its own, its caller's wait bounded as a verification's), bounded from the moment the lock was taken (`hold.go`, `stepOf`: the steps before the check and the check's own give-up half of `StopWriteBound` past the deadline, `VerifyDeadline`; each step after it as long after the later of the deadline and its own start; `abandonPending`'s and a claim's `StopWriteBound` from the lock; a prune's `VerifyDeadline` from it), and so is a holder's let-go of the snapshot's ownership, a step of the hold before the lock goes (`alsoLetGo`, whatever took it: a capture, a claim its caller did not take, a step that took it late), and of the lock itself (`releaseBound`), begun in the section that takes the mark, after which a give-up marks this process alone and writes no marker; a step past its bound given up, its own give-up ended (never by its caller's stop, after which its `INCOMPLETE` is still written), so the next rename or removal whose check observes the give-up is skipped, and a verdict's write is admitted only where its hold was not given up before it, the give-up's check and the step's registration one section of the hold's lock with no I/O in it (`publishOf`), its holder writing its `INCOMPLETE` in a step of its own where it is not: its holder answers `ErrCheckGivenUp` naming the step, runs no check and no prune, writes nothing but its `INCOMPLETE` (`deadline`, merged, so a completed verdict stays), drops what a step answers late, and keeps the slot, the lock and the ownership until every step it gave up has ended, each let go once, on a panic too (a check's recorded `INCOMPLETE`, `aborted`), `VerifyResult.Recorded` saying only that what it wrote landed; the folder is marked by an overrun alone, never at the lock nor for a wait that overran nothing (a stopped verification's worker that handed its `INCOMPLETE` to `abandonPending`, whose own hold marks once its own step overruns: its caller's give-up of that worker marks nothing from the hand-off on, its release included, while a step of its own that overruns marks as any does), with no filesystem asked (the key resolved at the lock, and each spelling the folder was reached by, made absolute against the working directory read once as the process started), and the mark stands until every hold is let go (two holds given up under one key each until its own end): meanwhile a verification, a claim or a prune behind it answers `ErrCheckStillRunning` at once, naming the snapshot, or the prune, and the step, in this process by its mark, asked before any filesystem, and in another by the marker beside the lock (`.check-still-running`), which counts only while the lock is held, another process on storage that takes no writes waiting its lock wait out (`ErrBackupsBusy`); the doctor asks this process's mark first and bounds its reads of the folder (`doctorBackupsBound`), one read of a folder out at a time; a shutdown does not wait for it, the process's end ending it (what stays open is backlog B653's)** (2026-11-09, backlog B653 PR 1, and its second to seventh rounds). **Don't write a verdict, prune or reap without the lock, go on where none is granted, take the lock in a folder a path's spelling names, check a snapshot whose record holds a `VERIFIED` before its veto is durable, write over a `VERIFIED`, or write one, without its veto, remove the veto before the sync has answered, let a check that did not end, or a lower level's `VERIFIED`, replace a completed verdict, run a verification's filesystem step on its caller's goroutine, let an abandoned step's hold go before it ends, run a step under the lock with no bound, let a hold given up go of the slot, the lock or the ownership before every step it gave up has ended, start a check, prune or verdict write after observing a give-up (the recovery `INCOMPLETE` and read-back still run), record what a step answers late, wait behind it, mark a hold at its lock or ask a filesystem to mark one or to read the mark, drop the mark before the holds are let go, clear a veto that stood before the verification over a `VERIFIED` it carries, or any veto for an `INCOMPLETE`, omit the give-up check immediately before each rename attempt or veto removal, promise atomic admission of those calls, admit a verdict's write once its hold was given up or check that give-up apart from the step's registration, ask a removal only its write's step whether it was given up, let a recheck attempt a veto creation or cleanup removal without checking both its step and hold immediately beforehand, give a write its caller's stop for its give-up, recheck a `VERIFIED` behind a veto where no directory can be synced or write `INCOMPLETE` over one there, prune after a recheck that recorded nothing, let an ownership or the lock go unbounded or after the lock, write a marker once the lock's let-go has begun, mark a wait that overran nothing, ask the working directory at a key's use, or leave a read of the folder behind for every doctor run.** `TestAPrunerRacingAVerificationSkipsItsRound`, `TestTwoVerificationsOfOneSnapshotWriteOneAtATime`, `TestVerifyBesideTheTickersVerificationOfOneSnapshot`, `TestAQuickCheckNeverUndoesAFullOne`, `TestAStoppedCheckNeverReplacesACompletedVerdict`, `TestASyncFailureAfterTheVerdictsRenameReadsAsNotVerified`, `TestAnUnsyncedVerdictReadsAsNotVerifiedEverywhere`, `TestAVerifiedRecordLeftForAFailedOneIsVetoedWhenItsWriteFails`, `TestAVerifiedRecordLeftForAFailedOneIsVetoedWhereItsBundleTakesNoFile`, `TestALeftVerifiedThatCannotBeRecordedReadsAsNotVerifiedEverywhere`, `TestAVerdictWrittenByAnotherCallerShowsOnTheJobsCardAtTheNextPoll`, `TestACancelledVerificationWritesIncomplete`, `TestAStopWithABlockedSyncReturnsWithinItsBound`, `TestATickerStoppedWhileItsVerdictsSyncHangsReturnsWithinItsBound`, `TestAStopWhileTheManifestReadHangsReturnsWithinItsBoundAndKeepsTheLock`, `TestAStopWhileTheLocksOpenHangsReturnsWithinItsBoundAndTakesNoLockLate`, `TestAVerificationPastItsDeadlineReturnsWithItsCallerStillWaiting`, `TestAClaimStoppedWhileItsLockOpenHangsReturnsWithinItsBound`, `TestATickerStoppedWhileAVerificationsStepHangsReturnsWithinItsBound`, `TestNoLockNoProtectedWork`, `TestBridgeBackupVerifyTakesTheBackupsFoldersLockWhateverPathItIsGiven`, `TestBridgeBackupVerifyRefusesWhatIsNotInItsInstallsBackupsFolder`, `TestARecheckWithNoDurableVetoIsRefusedBeforeItsCheck`, `TestANewVerifiedIsNotWrittenWhereNoVetoCanBeHad`, `TestAFreshProcessReadsNoVerifiedAVerificationCouldNotRecord`, `TestAnAbandonedCheckKeepsItsHoldsUntilItsCheckerEnds`, `TestAVerificationWaitingItsTurnHearsOfACheckGivenUp`, `TestAPanicInAVerificationLetsGoOfWhatItHolds`, `TestACheckThatDidNotEndInAnotherProcessHoldsTheFolderUntilItEnds`, `TestEveryStepUnderTheLockIsBoundedAndMarked`, `TestASlowStepWithinItsBoundLeavesNoMark`, `TestAVetoThatStoodBeforeAVerificationStaysOverTheVERIFIEDItCarries`, `TestARecheckGivenUpLeavesTheVetoItMade`, `TestARecheckWhereNoDirectoryCanBeSyncedChecksAndRecordsNothing`, `TestAGivenUpVerificationReadsItsRecordBack`, `TestTwoHoldsGivenUpUnderOneKeyEachStandsUntilItsOwnEnd`, `TestAStoppedVerificationsMarkStandsUntilTheWriteItStartedEnds`, `TestAStoppedVerificationMarksNothingUntilTheWriteItStartedOverruns`, `TestBridgeBackupVerifySaysWhatARecheckFoundWhereItCannotBeRecorded`, `TestTheDoctorNamesAHoldGivenUpWhileTheBackupsFolderDoesNotAnswer`, `TestRenameWithRetryUnsyncedCtxRenamesNothingOnceItsContextEnds`, `TestAWriteGivenUpLandsNothingOnceItResumes`, `TestAnUnchangedRecordKeepsItsVetoOnceItsWriteIsGivenUp`, `TestARecheckThatDidNotEndLeavesTheVetoItMade`, `TestAVetoGoesOnlyWithACheckThatEndedAndEarnsIt`, `TestARecheckThatRecordedNothingIsFollowedByNoPrune`, `TestAStoppedVerificationRecordsNothingOverAVERIFIEDWhereNoDirectoryCanBeSynced`, `TestAPruneThatDoesNotEndIsGivenUpAndMarked`, `TestALockThatDoesNotLetGoIsMarkedUntilItDoes`, `TestAGiveUpOnceTheLocksLetGoBeganWritesNoMarker`, `TestAnOwnershipIsLetGoBeforeTheLock`, `TestASpellingIsKeyedAgainstTheDirectoryTheProcessStartedIn`, `TestAHoldsContextEndsWithIt`, `TestACallersGiveUpAfterAHandOffMarksNothing`, `TestTheDoctorKeepsOneReadOfABackupsFolderThatDoesNotAnswer`, `TestTheTickerAndTheDoctorNameAPruneGivenUp`, `TestTheVerdictsWriteIsAdmittedInOneSectionWithTheGiveUp`, `TestAVerdictsWriteIsAdmittedOnlyBeforeAGiveUp`, `TestNoVetoRemovalBeginsOnceItsHoldIsGivenUp`, `TestNoVetoRemovalBeginsAfterItsWriteIsGivenUp`, `TestAVetoSetAsideIsKeptOnceItsStepIsGivenUp`, `TestARecordNotReadBackIsSaidApartFromItsWrite`, `TestSetAsideAsksItsHoldBeforeEachVetoAttempt`, `TestSetAsideRemovalFinishesAfterGiveUp` and `TestRecoveryStepsKeepFreshSignalsAfterTheHoldIsGivenUp` pin it. → History-rules-cli-serve.md

- **…and every snapshot takes one path, `backup.SnapshotAndVerify` (the capture, `CaptureMakingRoom`: `CaptureSnapshot`, which owns its snapshot from right after it makes the folder until its verification has ended, and once more where a full disk was given room (B1811); then `FinishCapture`: the verification and, under the same hold of the lock, the prune after it whatever the verdict), whose `Result` tells a failed capture from a kept bundle whose verification failed or did not finish: the ticker and `bridge backup` take it and say what was kept, `bridge backup` exiting 1 for a kept snapshot that is not a verified recovery point, and where a verdict was not recorded each (`--verify` too) says what the check found and, apart, what the record reads, of a snapshot not checked again the record an earlier check left, and of a verification given up how far its write went (`VerifyResult.Write`: "it wrote nothing" only where no write began, "its write did not finish" where one began and was given up) and what its record reads as read back, or that it could not be read back (`RecordRead`), and in every case a record not read back is said so, and why (`VerifyResult.ReadErr`: its read failed, or its read-back was given up), never printed and never stood in for by what the check found, how far the write went said from its outcome (`VerifyResult.Write`) apart from it, so a durable write whose read-back failed says it wrote its record and exits 1 (`ErrRecordNotReadBack`, joined to any other error, each keeping its identity), and the console's job logs one with its write's outcome, never as a verdict not recorded, and of a prune a recheck that recorded nothing skipped, that cause; the console's create takes the capture, answers once it is written, and runs `FinishCapture` as a job on the server's own context; with retention on the prune keeps the `keep` newest and beside them, beyond `keep` if it must, the newest snapshot whose database is `VERIFIED`, while none is the newest written before verification, the newest whose database is `FAILED` or `INCOMPLETE`, one at most, and every snapshot a reader reads `PENDING` (`keptByRecovery`), and removes none whose owner holds it as it is removed (`ownedNow`), and with it off nothing changes; the orphan sweep spares a capture under way; the startup pass is one rule (`decideStartupPass`): no snapshot where one from the last day has a database `VERIFIED`, nor where the newest from the last day owes its check (its database `PENDING` or `INCOMPLETE`), which it leaves to the live owner that holds it, or else claims (`backup.Claim`) and verifies in place, taking a snapshot after it where that check finds the database `FAILED`, whether or not its record could be written, or answers `ErrRecheckNotRecorded` with a vetoed read-back and a FAILED component in its own finding (`Found`), never from a leftover veto alone; otherwise a snapshot; so a restart loop keeps one snapshot, which the first start that lives verifies; where the backups folder grants no lock (`backup.ProbeBackupsLock`) the ticker takes none while the newest snapshot owes its check, nor while a check that did not end holds the folder (`backup.StuckCheckOf`), each read of the folder before a capture, its startup listing's too, bounded by the stop (`readBounded`), and `bridge doctor`'s `backup-lock` and `backup-check` lines say why; the check runs on a thread of its own at the lowest priority, its reads paced; `bridge doctor`'s `backup-newest` and `backup-verified` (their hints commands the CLI takes as worded, `--full` after the snapshot, the config given as `--config <bridge.yaml>`, the one the doctor read), `GET /api/backups` and the Jobs and Settings views read the manifests alone (`backup.ReadStatus`), never a verification or the live database, and name no path** (2026-11-09, backlog B653 PR 1, and its second to seventh rounds). **Don't prune the newest database-`VERIFIED` snapshot or one whose owner still owes it its check, keep a `PENDING` whose owner is gone by its age, decide the prune, the startup pass or the newest verified by the files' verdict, capture at a start beside a snapshot from the last day that owes its check, skip the prune after a kept snapshot for its verdict, verify a console snapshot on the request's context or leave it `PENDING` with no job to finish it, capture on a cadence where no lock is granted while the newest owes its check, or beside a check that did not end, decide the check in place on its record, read the folder before a capture on the ticker's own goroutine, advise a bridge backup command with no `--config`, say a verification given up recorded what its record does not read, say it wrote nothing of a write that began, print a record it did not read back or what a check found in its place, word a write from the error rather than its outcome, say a durable write whose read-back failed was not recorded, or let a reader run a verification.** `TestThePruneKeepsWhatRecoveryNeeds`, `TestACertificateThatDoesNotMatchItsBaselineStillAnchorsRecovery`, `TestADeadCaptureIsPrunedAndALiveOneIsKept`, `TestAQueuedVerificationKeepsItsCaptureFromThePrune`, `TestAClaimedSnapshotIsKeptFromThePrune`, `TestTheReaperSparesACaptureUnderWay`, `TestAClaimTakesOnlyWhatNoLiveOwnerHolds`, `TestRepeatedFailedVerificationsThroughTheTickerAndBridgeBackupStillPrune`, `TestRepeatedFailedVerificationsThroughTheConsolesCreateStillPrune`, `TestACancelledCreateRequestLeavesTheVerdictToCome`, `TestBridgeBackupVerifiesWhatItKeepsAndSaysSo`, `TestBridgeBackupVerifyRecordsAndSaysTheVerdict`, `TestTheStartupPassFollowsTheNewestRecentSnapshot`, `TestARestartLoopTakesOneSnapshotAndTheFirstBootThatSurvivesVerifiesIt`, `TestABackupsFolderGrantingNoLockGrowsByOneSnapshotAndTheDoctorSaysWhy`, `TestTheDoctorTheAPIAndThePrunerAgreeOnEveryState`, `TestTheDoctorsVerifyHintsAreCommandsTheCLITakes`, `TestBothDoctorsCarryTheBackupLines`, `TestTheReadsArePaced`, `TestTheVerificationRunsOnAThreadOfItsOwn`, `TestAStartupCheckThatFindsTheDatabaseFailedTakesASnapshotWhetherOrNotItsRecordIsWritten`, `TestATickerStoppedWhileItsStartupListingReadsANamedPipeReturnsWithinItsBound`, `TestATickerStoppedWhileItsProbeOfTheLockHangsReturnsWithinItsBound`, `TestTheTickerTakesNoSnapshotWhileACheckThatDidNotEndHoldsTheFolder`, `TestBridgeBackupVerifySaysWhatAGivenUpVerificationsRecordReads`, `TestTheTickerSaysWhatAGivenUpVerificationsRecordReads`, `TestTheStartupPassSaysWhyARecheckThatRecordedNothingPrunedNothing`, `TestBridgeBackupVerifySaysTheWriteAndTheReadBackApart` and `TestTheTickerSaysTheWriteAndTheReadBackApart` pin it, and the console's `TestTheConsoleSaysARecordNotReadBackApartFromItsWrite`. → History-rules-cli-serve.md

*Why here.* `internal/backup` and the backup commands load `cli-serve.md`
(and `config-lifecycle.md`, at its budget), beside B745's bullet on the
player's files in a snapshot, and the doctor's backup lines are
`internal/doctor`'s, which loads this file too. The console's half is
`admin-console.md`'s B653 bullet, and the generated schema `scanner.md`'s.
Since 2026-12-08 (B1251) this entry's line and B745's are in `backup.md`,
split from `cli-serve.md` for its budget, which loads with the same backup
code and with both doctors' wiring of the backup lines.

*What main did.* A snapshot's manifest named its files and said nothing of
their bytes, and nothing read a snapshot back, so a copy damaged on its way
to the disk, or since, was found by the restore that needed it. The prune
kept the `keep` newest by time and deleted the rest whatever they held, so a
run of bad snapshots pruned the last good one; the startup snapshot was
skipped for any snapshot younger than a day.

*The database's check.* `mode=ro` alone, over a database whose header says
WAL, as the live store's does, makes a `-shm` and a `-wal` in the bundle
(measured 2026-11-08 with the module's SQLite, modernc.org/sqlite v1.61.0),
and a second verification would then refuse its own leftovers as sidecars.
`immutable=1` makes nothing. The
open goes through modernc's read-only VFS over a filesystem that serves the
file the verification already opened, under one name, every other name
answered as not there, so SQLite cannot open or create a journal, and the
bytes it reads are the ones the baseline was compared with, the same open
(`os.SameFile` against the Lstat before it). Every read, the hash's and
SQLite's, goes through one pacer that asks the check's context first, which
is how a stop reaches a statement SQLite is in. The functions the expression
indexes call are registered for every connection by internal/manifest, so
`--full`'s `integrity_check` evaluates them. A check that ends in an error
(a page SQLite cannot read) fails, and so does one that answers anything but
exactly one `ok`: a NULL in a NOT NULL column, written while the schema said
otherwise, is answered as a row (`NULL value in scan_state.v`) and no error
(measured 2026-11-09), and the damaged-page test alone, whose damage ends in
an error, passed a check that took any answer but an error (B653's control
A4). `quick_check` does not compare an index with its table, which is why
the public page says so and `--full` exists. The schema a `user_version` requires is generated from the ladder
(scanner.md's B653 bullet), never written by hand.

*One writer.* The lock is the kernel's on the open file (flock,
LockFileEx), so two opens in one process exclude each other as two
processes do, and a crash drops it; the file stays and means nothing
without the lock on it. Before the lock a verification takes this
process's one slot, so the bridge runs one verifier at a time and a second
waits its turn. The bridge's own verifications wait for the lock as long as
another process's may run (`AutoLockWait` is `VerifyDeadline`, 30 min), so a
fresh snapshot's check waits behind a `--verify --full` at a terminal
rather than leave its snapshot `PENDING`; `--verify` waits 15 s and says
the folder is busy. Where the try's answer is one `fsutil.KeepsNoLocks`
reads, nothing protected runs (the second round, below); the first round
went on without the lock there.
The merge keeps what a record says that a later check could only weaken: a
check that did not end replaces only a `PENDING` or an `INCOMPLETE`, a quick
`VERIFIED` never a completed full check, and a `FAILED` replaces anything.

*Publication.* Once the manifest's rename has landed every reader reads the
new record, so a folder sync that fails after it cannot be taken back by an
error: a `VERIFIED` read after that error would be a recovery point nobody
knows survives a crash. The veto is a separate entry whose presence alone
vetoes, put before the rename and removed after the sync, so whichever step
fails, the veto's own removal included, every reader (the doctor, the
console, the pruner, the startup skip) reads `INCOMPLETE` (`unsynced`); a
crash meanwhile leaves the old record or the new, with or without the veto,
and each reads `VERIFIED` only from a check that passed. Rejected: writing
`VERIFIED` only after a sync, since the rename is what publishes it and the
sync comes after; a second state rewritten once synced, which has the same
window at its own rename. Where no directory can be synced (Windows), the
write is atomic and not known to be durable: a crash can leave the previous
record, a `PENDING` among them, which reads `INCOMPLETE` once `PendingBound`
has passed, subject to round 12's no-barrier recheck residual when disqualification
cannot be written or survives no crash. The veto takes the manifest's owner (`fsutil.KeepOwner`, the job writers' rule
in `config-lifecycle.md`), so a `--verify` run as root leaves the service a
veto it can make and remove as its own, and one there already, of any
owner, is kept, its presence alone being the veto: a root-owned veto the
service could not open would have kept it from recording any `VERIFIED` of
that snapshot again (`TestJobWritersKeepTheInstallOwner` found it).

*A stop.* One bound, counted from the first wait that sees the stop and
shared by the check's return and the write, so a stopped verification
returns within `StopWriteBound` (2 s) of seeing it whatever it was doing, a
read a hung mount holds included; serve's wait for the backup ticker
(`backupShutdownWait`, 45 s) is far longer. A verification stopped before it
began, in the slot's queue or the lock's wait, writes `INCOMPLETE` over its
`PENDING` within the same bound. `PendingBound` is `VerifyDeadline` plus
`AutoLockWait` plus ten minutes; since the second round it reads only a
`PENDING` with no owner lock to ask, and one this bridge captures is read by
its owner. The first round's bound covered the check and the write alone,
and the second puts every step that can wait on a filesystem under it.

*The prune.* Every decision reads the database's verdict alone: a snapshot
whose files failed (a certificate rotated by hand into it, say) and whose
database is `VERIFIED` is still the recovery point. The newest verified one
stays however many failed ones come after it; while none is, the newest
written before verification stays, which is all an upgraded bridge has
until its first check passes; the newest that failed or did not finish
stays as evidence, one at most, so a run of failures neither fills the disk
nor erases what they found. The prune runs after every kept snapshot,
whatever its verdict: a bridge whose every check fails still prunes. Inside
`Finish` it runs under the verification's own hold of the lock, so no other
process's prune runs between the verdict and it.

*Readers.* `backup.ReadStatus` reads the manifests and nothing else: no
surface runs a verification or opens the live database to say what a
snapshot is. A snapshot is named by its folder's name, a time stamp, and no
line or body names a path. The record is in `ops/engineering-log.md`,
2026-11-09, B653.

*The second round* (Codex's and the Claude API's review of the first, and
both reviews of its brief). **A restart loop.** On an upgrade every
snapshot is legacy and none is `VERIFIED`, so the first round's startup
skip no longer held, and a boot that died before its verification ended
(an OOM kill, a panic loop under `Restart=always`) captured again at every
start, each capture a `PENDING` younger than `PendingBound` that every prune
kept: hundreds of database copies before the first prune could drop one. A
capture now owns its snapshot from right after it makes the folder until its
verification ends, through the kernel's lock on `.verification.lock` in it
(`owner.go`), which a dead process lets go; a reader reads a `PENDING` whose
owner is gone as `INCOMPLETE` at once, and the prune keeps a `PENDING` only
while a reader reads it so. The startup pass is one rule,
`decideStartupPass`: where the newest snapshot from the last day owes its
check and no live owner holds it, the boot claims it under the folder's lock
and verifies it in place, capturing only where that check finds the
database `FAILED`, so a restart loop keeps one snapshot and the first boot
that lives verifies it (a recent `FAILED` is no reason to skip: it is not a
recovery point). Rejected: one hold of the folder's lock across the capture
and its verification, which blocks every other process's check and prune for
a whole capture and still says nothing of the snapshots it does not hold;
and protection by age, which the queue's own wait outlasts (five captures
queued behind one 25-minute check passed `PendingBound` before their turn).
The lock file is the per-snapshot marker the review asked for: keyed by its
owner, released when its owner dies. Where a lock is carried out as a POSIX
record lock (a Linux NFS mount), a second open of a lock file in the
owning process takes the owner's lock again and its close lets it go, so
this process asks its own records first (`ownedHere`, `folderTokens`) and
never opens a lock file it holds.

**A `VERIFIED` left behind.** The first round's veto covered a record that
would hold a `VERIFIED`, and a verified snapshot whose check then failed
both verdicts, its write failing before the rename, kept a `VERIFIED` every
reader read. The veto now goes in place wherever either record holds one,
beside the bundle where the bundle takes no file, and stays where its owner
cannot be given; where neither can be made the write goes on, since landing
the `FAILED` is the better outcome, and only a write that fails then too
keeps the old record, `ErrRecordKept` saying so to its caller. The veto's
making moves the backups folder's modification time as the write does, so
the console's Jobs card, which caches what the folder holds by that time,
reads the folder again.

**The lock's name, and no lock.** `bridge backup --verify .` inside a
snapshot made `.backups.lock` in the snapshot, and a link to a snapshot in
the link's folder, so a verification and a prune could run side by side.
The snapshot and the backups folder are resolved now and compared by
`os.SameFile` (a spelled comparison refused every snapshot on macOS, whose
temporary folders are reached through `/var`), the install's config names
the folder, and a snapshot outside it is refused. Where the try is answered
as no lock granted nothing protected runs, since ENOLCK does not show that
no other process is checking or pruning: the verification answers
`ErrBackupsUnlocked`, the prune and its orphan sweep are skipped (the sweep
ran before the lock in the first round), and, so that a folder that never
grants a lock does not grow by a snapshot a pass, the ticker takes none
while the newest owes its check, and the doctor's `backup-lock` line says
why.

**The bound.** The first round's stop bound covered the check and the
write; the manifest's reads, the lock file's open and its wait ran on the
caller's goroutine, and a check its context could not reach was given up on
the caller's stop alone, never on the deadline. Every step now runs on one
worker that holds the slot, the lock and the ownership until it ends, so an
abandoned step keeps its hold and nothing protected runs beside it, in this
process or another; a lock taken after the stop is let go at once, and the
deadline frees a hung check. The record is in `ops/engineering-log.md`,
2026-11-09, B653 PR 1 round 2.

*The third round* (Codex's and the Claude API's review of the second, and
both reviews of its brief). **A check given up.** The second round gave a
check its context could not reach up past its deadline, and let go of the
slot, the folder's lock and the capture's ownership as its worker returned,
the check's goroutine still reading the bundle, and pruned after it: another
verification or a prune could run beside a check with the snapshot's files
open. The worker now answers its caller first and lets go of each hold,
once, only when the check's goroutine has ended; it runs no prune, records
the `INCOMPLETE` it gave up with and drops what the check answers later, and
marks the folder, so a verification, a claim or a prune behind it answers
`ErrCheckStillRunning` at once rather than wait (in this process by the mark,
in another by the marker it writes beside the lock, read only while the lock
is held and removed by the next holder), and the doctor says so
(`backup-check`). A shutdown does not wait for it: the process's end ends it.
A check that panics records `INCOMPLETE` (`aborted`), and a panic in the
worker's own steps answers an error; either lets go of all the same.
Rejected: deferring the prune until the check ends, which needs a holder for
it once its caller has gone; and ending the goroutine at the deadline, which
Go cannot do. What stays open here is backlog B653's.

**No `VERIFIED` survives a failed write.** Where no veto could be made, the
second round wrote over a `VERIFIED` all the same, or, for mixed verdicts,
returned before its rename with the database still read `VERIFIED` beside a
check that found it `FAILED`; and its veto, made just before the write and
synced best effort, left the time between the check and the write, and a
rename the folder's sync did not make durable, with nothing durable beside
the old record. A check of a snapshot whose record holds a `VERIFIED` now
puts the veto in place, and syncs its folder, before it begins (`setAside`),
and where that cannot be had checks nothing (`ErrRecheckRefused`, which the
CLI says apart from a check whose write failed, with the record an earlier
check left): a crash or a failed write at any point after leaves the old
record behind a durable veto. Any other write of a `VERIFIED` with no veto
writes nothing. The record names its folder, and a reader reads a record of
another folder as `UNVERIFIED` (`other-snapshot`); a record has no
generation of its own, since a crash that brings an old record back finds the
durable veto beside it. Rejected: removing the record before the check,
which leaves a bundle with no manifest for the orphan sweep to reap; and two
records, which moves the question to which of them a reader trusts.
`bridge backup --verify` and the ticker say what a check found and, apart,
what the record reads, and the startup check in place decides on what the
check found.

**The ticker's reads, and the doctor's hints.** The ticker read the backups
folder before a capture (its startup listing, the lock's probe) on its own
goroutine, so a hung mount, or a named pipe where a manifest goes, held its
stop past every bound: each read runs bounded by the stop now
(`readBounded`). The doctor's hints named no config, and their test put one
in front of each; they give `--config <bridge.yaml>`, the one the doctor
read, and the test runs each as worded. The record is in
`ops/engineering-log.md`, 2026-11-09, B653 PR 1 round 3.

*The fourth round* (Codex's and the Claude API's review of the third, and
both reviews of its brief). **Every hold bounded from its lock.** The third
round bounded the check alone: putting the veto in place (its folder's
sync), the verdict's write, the prune after it and the read-back ran under
the lock with no bound and no mark, and so did `abandonPending`'s write of
`INCOMPLETE`, so storage that answered reads and not writes held this
process's slot, the folder's lock and the capture's ownership while the
verification's caller lived (for the ticker, serve's whole life), other
verifications waiting their turn, prunes answering busy and the doctor
saying nothing; and a step that answered after its caller had been answered
went on to a fresh check and a prune. Each step under the lock runs on a
goroutine of its own now, bounded from the moment the lock was taken
(`hold.go`), and a step past its bound is given up: its holder answers, runs
no check and no prune, writes nothing but its `INCOMPLETE`, and keeps all it
holds until every step it gave up has ended; the folder is marked by the
overrun alone, with no filesystem asked, and the mark, which every reader
asks before any filesystem or bounds, stands until every hold is let go.
Rejected: a mark at the lock, which would refuse every healthy concurrent
run and show the doctor a stuck check for each; and a watchdog in the
caller alone, which cannot tell a slow step from a hung one, nor keep the
worker from its next step. Across processes the marker cannot land on
storage that takes no writes, and another process answers `ErrBackupsBusy`.
Run twenty times under the race detector, the step test then found two
holds of one folder given up at once, a stopped verification's worker and
the write of `INCOMPLETE` it started, whose marks shared a key: the later
overwrote the earlier and its end erased the key while the other hold
stood, and the worker's mark named its wait for the lock and went with the
worker while the write, within its own bound still, had none yet. A key
keeps every mark now, and the worker names the write and keeps its mark
until the write has ended, though its slot goes as it ends. Rejected:
keeping the slot until the write ends, which leaves this process's other
verifications waiting behind a hung write wherever the worker's caller
took its answer before giving it up.

**No veto cleared over a `VERIFIED` carried over.** The third round removed
every veto once a write landed, so a retry beside the veto a failed write
left (stopped before it began, past its deadline, given up, panicking, or a
quick `VERIFIED` over a full one) cleared it over the `VERIFIED` the merge
carried over, and the pruner, the doctor and the console took for a
recovery point a snapshot a completed check had found damaged. A veto goes
now only where the record is wholly what the check found, or where none
stood before the verification began. Each removal checks the give-up just
before its call; the seventh round below states the check/call window and
the late-removal exception for a recheck too. Rejected: never clearing
a veto beside a `VERIFIED` carried over, which keeps the veto a completed
quick check made over a full `VERIFIED` nobody doubted, so a routine recheck
would leave the snapshot read `INCOMPLETE` until the next full check.

**No recheck recorded where no directory can be synced.** On Windows
`fsutil.SyncParentDir` is a no-op that answers nil, and the third round took
a veto not known durable for a durable one. Where `fsutil.SyncsParentDir` is
false a recheck runs, says what it found and records no new verdict
(`ErrRecheckNotRecorded`). Round 12 supersedes the original no-veto rule:
a completed finding that disproves a VERIFIED component vetoes the record
before read-back, while an INCOMPLETE leaves it alone; see round 12 below. Rejected: refusing the check as well, which would
leave a Windows operator no way to learn of damage.

**What the record reads.** `VerifyResult.Recorded` was true for a give-up
whose merge kept a completed verdict and wrote nothing, and the CLI and the
ticker said "not recorded" of an `INCOMPLETE` that was written; `Recorded`
says now that what was written landed, and both say whether a give-up wrote
its record and what that record reads as read back. The round-3
fresh-process test's header claimed round 2 red on every reader; it says
now what round 2 did, case by case, and pins the refusal by the check the
process began. Codex's fourth finding on round 3, in code this PR does not
change, is backlog B826. The record is in `ops/engineering-log.md`,
2026-11-09, B653 PR 1 round 4.

*The fifth round* (Codex's and the Claude API's review of the fourth, and
both reviews of its brief). **Each rename attempt checks the give-up.** The fourth
round gave a step up and answered its caller, and the step's write went on:
once a stall inside its staging or before its rename ended, it renamed its
`VERIFIED` into place and removed the veto, so a caller told the
verification was given up, with nothing recorded, was followed by a record
every reader took for verified; and so did `abandonPending`'s `INCOMPLETE`.
Each step under a hold has a give-up of its own now, which only that step's
give-up ends (its bound, or its caller's abandon of the hold while it runs),
and a write asks it before every attempt at its rename and before it removes
a veto. The check and call are not atomic: an attempt that passed its check
can still run if the give-up arrives before the syscall, and a rename
attempt already begun finishes afterward. The reporters say a write given up did not
finish, never that it wrote nothing. Rejected: the caller's context as that
signal, which a plain stop ends too, after which the worker must still write
its `INCOMPLETE`.

**A veto only for a check that ended.** The fourth round let a recheck that
ended `INCOMPLETE` within its bound (past its deadline, stopped, or on a
panic) remove the veto it had made wherever none stood before, so the
`VERIFIED` its record carried over read verified though the recheck never
finished. A veto goes now only where every verdict the record carries over
was matched by a `VERIFIED` in what the check found (a quick check over a
full one, where no veto stood before), and never for an `INCOMPLETE`.

**No prune on a record a recheck could not keep.** Where no directory can be
synced, round 4 left a disproved `VERIFIED` readable, and the prune under
the same hold trusted it and could remove the older good snapshot. Round 12
also vetoes that record for later readers and prunes, subject to its stated
write-failure and crash residuals. A recheck that recorded nothing, there or refused for
want of a durable veto, is followed by no prune; the next snapshot's prune
runs as usual. `abandonPending` keeps the platform rule: no write over a
`VERIFIED` where no directory can be synced.

**Every holder and every step bounded.** The prune run on its own held the
lock with its removals unbounded; letting go of the lock and of the
snapshot's ownership had no bound; and an ownership a claim took late, or
that its caller never took, was let go on goroutines nothing waited for,
after the lock. The prune holds the folder as every holder does; the hold
lets go of the ownership before its lock, as a bounded step, and of the lock
within a bound too, its let-go begun in the section that takes the mark, so
a give-up after it writes no marker beside a lock no longer held. A stopped
verification's worker that handed its `INCOMPLETE` to `abandonPending` marks
nothing while it waits, and the write's own hold marks once its own step
overruns. Rejected: the fourth round's mark there, which named a wait that
had overrun nothing. Run twenty times under the race detector, the first
form of that quiet, which ended as the worker's release began, let the
caller's give-up, landing as the worker answered, mark the folder at the
worker's wait for the lock once in twenty; the quiet holds now for the
caller's give-up for the hold's whole life after its hand-off, and a step of
its release that overruns marks as before. A spelling's key is made
absolute against the working directory read once as the process starts, a
hold's context ends with it, and the doctor keeps one read of a folder out
at a time. Restore's lock on its source snapshot is backlog B826. The record
is in `ops/engineering-log.md`, 2026-11-09, B653 PR 1 round 5.

*The sixth round* (Codex's and the Claude API's review of the fifth, and
both reviews of its brief). **No write admitted after a give-up.** The
fifth round handed each step a fresh signal of its own, which only that
step's give-up ended, so a give-up between a verification's last check of
its hold and the registration of its verdict's write found no step of the
write's to end, and the write admitted then ran on a live signal: it
published the check that had ended, and cleared the veto, after its caller
was told the verification was given up. The check of the give-up and the
registration of the write's step are one section of the hold's lock now,
with no I/O in it: a give-up before it refuses the write, which never runs,
and the worker writes its `INCOMPLETE` in a step of its own; a give-up after
it ends the signal the write was registered with. Rejected: running the
write on a signal ended at its admission, which lands nothing, the
`INCOMPLETE` it must still write included.

**Each veto removal checks the give-up.** The fifth round asked the
write's signal once before its removals, and the unchanged record's branch
before its lookup of the veto, so a stall in the first removal, or in the
lookup, let the next removal run after the give-up. Every removal asks now,
immediately before it, the write's signal and its hold's give-up, since a
write begun after the hold was given up, the `INCOMPLETE`'s, has a signal
no earlier give-up ended. The check and removal are not one atomic
admission: a give-up between them still lets that removal run, and a
removal already begun finishes after the give-up. Only successful removal
of the last effective veto exposes what the completed check found and the
write made durable. Rejected: keeping the veto until that removal settles,
which would mean a removal no give-up can interrupt and a write that waits
on it past its bound. `setAside`, putting a veto in place before a recheck,
checks both its step's signal and its hold before each creation attempt
and cleanup removal, including if its step registered after abandonment.
A veto creation or removal that passed its check may finish after the
give-up. Successful removal of the last effective veto restores the earlier
check's record as it stood before the recheck. A second veto or failed
removal keeps the conservative reading; read-back reports its observation
at that time, not the eventual result of an in-flight call.

**The read-back said apart from the write.** The fifth round's read-back
answered only whether it read the record, and the CLI printed what the check
found in its place: a quick check that found `VERIFIED` over a record whose
full check had `FAILED`, its read-back failing, printed `VERIFIED` and
exited 0. The read-back says why it read nothing (its read's failure, or its
own give-up), the verification answers `ErrRecordNotReadBack` beside
whatever else it answers, each error keeping its identity, and the CLI, the
ticker and the console say what the write did from its outcome and, apart,
that the record could not be read back, or that its read-back was given up:
never what the check found as the record, and never that a durable write
failed or was not recorded. The record is in `ops/engineering-log.md`,
2026-11-09, B653 PR 1 round 6.


*The seventh round* (2026-11-10). The lock-free checks directly before each
removal, rename attempt and pre-recheck veto creation remain deliberate:
no new `h.mu` admission and no I/O under it. The check/call gap permits the
operation to run after a give-up, and each operation already begun when the
give-up lands finishes afterward. `setAside` asks the hold as well as its
step before both candidates and cleanup; ordinary `stepOf` still starts
`stepIncomplete`, `stepReadBack` and `abandonPending`'s INCOMPLETE after a
give-up with fresh signals. The admission pin injects abandonment after
lock acquisition but before the check, rejecting a check moved immediately
before `h.mu.Lock`, and observes an abandonment blocked on the mutex in the
registration case instead of assuming a 200 ms wait proved it tried.

The refused-recheck fixture parks bundle-veto removal after failed syncs.
It covers one veto (the late removal restores the earlier record) and two
(the root veto survives and the record still reads INCOMPLETE). The console
switches on every error's `Write`: only none/failed say not recorded;
not-durable says written, not known durable; unfinished says the write did
not finish before give-up. Every branch logs `write` and `recordRead`,
including shutdown errors. Its sync-failure case injects the directory
barrier with `SetSyncVerdictForTest`, observes FAILED already published,
and checks the log and subsequent console read. Validation is delegated to
the orchestrator; this edit-only round ran no builds, tests or docs checks.
The record is in `ops/engineering-log.md`, 2026-11-10, B653 PR 1 round 7.


*The eighth round* (2026-11-10). A caller that stops waiting cannot infer
that nothing was written. `verifyAndThen` returns `WriteUnknown` when its
outer expiration wins, or a recovered worker panic leaves no outcome.
`abandonPending` returns its completed INCOMPLETE publication's outcome to
both cancellation handoffs (slot queue and folder-lock wait); a missing
answer is unknown. These handoffs do not invent a record read-back. Every
consumer uses `Write`, including CLI and ticker errors with empty `Found`.
The console logs shutdown errors with `write` and `recordRead`, and calls an
unknown outcome unknown. Its deterministic outer-expiration case parks the
worker answer and asserts the expiration hook; a separate uncancelled case
lets the worker report its unfinished write. Both observe FAILED already
published before the directory sync stalls. Additional cases cancel
`ScanCtx` during the check and give up a staged write.

Pins: `TestAStopBeforeVerificationReportsItsIncompleteWrite`,
`TestTheConsoleReportsCancellationAndEveryWriteHandoff`, and
`TestTheReportersKeepWriteProgressWithoutAFoundVerdict`. The fixture and
cleanup invariants are in `History-rules-build-ci-tests.md`'s eighth-round
entry; the supporting record is in `ops/engineering-log.md`.


*The ninth round* (2026-11-10). An outer expiry remains `WriteUnknown`:
a record may have been written, or may still be: the verdict, or INCOMPLETE
once the stalled step ends. Rejected publication falls back to
`stepIncomplete` with a fresh signal, and a blocked lock attempt can still
hand off to `abandonPending`. Never infer `WriteNone` from the absence of an
admitted verdict write at expiry.

`TestAVerificationPastItsDeadlineReturnsWithItsCallerStillWaiting` now also
parks recovery before publication and independently parks the worker answer,
asserts the outer-expiry hook and Unknown while the record is PENDING, then
releases recovery and reads INCOMPLETE from disk before releasing the answer.
The original worker-answer case still proves the shorter check deadline.

The ticker suppresses an outer expiry's shutdown error when
`ctxerr.WithoutCancellation` leaves nothing and `Found` is empty: its verdict
is unknown. Round 11 below supplies the rule when a verdict is known.
A step given up, a record not read back, or a write failure accompanying
cancellation is still reported. The contrasting cases
are in `TestTheTickerSilencesOnlyCancellationWithoutAnotherFailure`.
`TestTheReportersSayWhenAnIncompletePublicationWasNeverReadBack` uses
`abandonPending`'s actual shape (INCOMPLETE Found, WriteRecorded, RecordRead
false, ReadErr nil): it says "its record was not read back", never "could
not be read back". No reporter behavior changes in this round.


*The tenth and eleventh rounds* (2026-11-10). The ticker decides shutdown
silence from the verdict. Round 10 joined a non-cancellation verdict to the
context error in one `verifyHeld` stop branch. Round 11 removes that join:
both stop branches return the stop's own error, preserving CLI and console
behavior and covering a stop that arrives between those branches.

With an error, the ticker is silent only when `ctxerr.WithoutCancellation`
leaves nothing AND `Found` is empty, passing or `CancelledOnly`. An empty
`Found` at outer expiry means the verdict is unknown, even if the worker
later publishes an aborted or expired verdict. A known non-cancellation
verdict is reported by the found-verdict branch with its write words; when
no other failure remains, the line ends with `res.VerifyErr`, never `<nil>`.
With no error, silence requires a stopped context and a `CancelledOnly`
read-back `Record`; passing records still use the normal success output.

`Verification.CancelledOnly` requires the database to be VERIFIED,
UNVERIFIED with only `ReasonNoDatabase`, or INCOMPLETE with only
`ReasonCancelled`; the files must be VERIFIED or INCOMPLETE with only
`ReasonCancelled`; at least one must be that cancelled INCOMPLETE. Anything
else is reported, including PENDING or any other UNVERIFIED beside a
cancelled verdict. Never decide silence from the database's state alone,
from the context ending alone, or from the error without its found verdict.

`TestTheTickerReportsAPanickedCheckAtShutdown` reproduces the overlap by
panicking in the real database check and cancelling through
`SetAfterCheckForTest`, requires bare `context.Canceled` (not merely
`errors.Is`) and database/files INCOMPLETE: aborted on stderr. Its second
case stops after the worker answer, exercising the no-error path.
`TestTheTickerReportsFoundVerdictsBesideCancellation` requires aborted,
deadline and FAILED found verdicts beside bare cancellation to reach stderr
with the write/read-back words and the stop's own error; cancelled, empty
and passing found verdicts stay silent.
`TestTheTickerSilencesOnlyCancelledRecordsAtShutdown` includes a cancelled
database beside failed or aborted files, cancellation-only contrasts,
missing and extra reasons, and round 11's database PENDING, no-baseline,
unknown-record or other-snapshot beside cancelled files, plus files PENDING
or UNVERIFIED beside a cancelled database. Each non-cancellation row requires
its verdict on stderr with no stdout.

The expiry error is built by `verifyExpiryError` in production and exposed
through `VerifyExpiryErrorForTest` for the outer-expiration reporter case.
A change in its wrapped causes must reach that case; its control adds a
non-cancellation cause to the constructor and requires silence to fail.
The supporting record, round-10 orchestrator validation and round-11
control handoff are in `ops/engineering-log.md`. Round 11's controls restore
only the shared join, only the old ticker error branch, and loosen each side
of `CancelledOnly` separately. No round-11 execution is claimed by the
edit-only worker.

## B653 PR 1 round 12: disproved records and precise verification reports

A no-barrier recheck (Windows, or `SetSyncsParentDirForTest(false)`) still
leaves the manifest byte-identical and answers `ErrRecheckNotRecorded`.
A completed component check disproves it when that component was VERIFIED
and is now FAILED, even beside an INCOMPLETE component (round 13).
Before read-back, `verifyHeld` runs `putVeto` in a bounded step and stamps the
backups root while step and hold permit it. Round 13 guards both attempts
and stamping, reporting a skipped stamp separately from veto presence. The existing bundle veto, or its root fallback, makes shared
`readVerdict` downgrade the old VERIFIED to INCOMPLETE: unsynced for List,
NewestVerified, doctor, console, startup and subsequent prunes. The Jobs
cache sees that stamp on its next poll. A files-only disproof also vetoes
the record: the veto is of the record, not just the prune's anchor choice.

This cannot promise crash durability where directories cannot be synced.
If neither veto location can be written, the error explicitly says the
disproved record could not be vetoed and a later process may still trust
its stale VERIFIED. The current verification skips its prune, as every
recheck that records no new verdict does. Skipping that prune is not a
persistent solution to failed disqualification, and the guide says so.
After a successful veto, `keptByRecovery` is unchanged: configured newest,
older trustworthy anchor, one evidence snapshot, and pending snapshots;
intermediate failures still go. An INCOMPLETE component itself disproves
nothing; a completed failure of its sibling can still require a veto.

The staged manifest uses `tmp.Chmod(0o600)` on its open descriptor before
sync and close. Its test replaces the exact staged pathname at a per-call
seam before that mode change, asserting the target's mode, not just bytes.
The stuck marker removes an existing entry (ignoring only not-exist), then
creates with O_EXCL. A nonempty directory that cannot be removed ends the
attempt; a racing replacement ends exclusive creation without following
it. A per-mark seam pins the removal/create window. The Unix staging race
is skipped on Windows, which does not permit replacing that open file;
marker symlinks are exercised where the Windows account can create them.

Schema table and column collection distinguish missing names from query,
Scan and iteration errors. `columnsOf` checks `rows.Err()` after the loop,
even when every required name arrived. The caller reports cancellation as
INCOMPLETE and other read failures as open-failed. The tests use a
per-connection SQL driver, injecting the three failures separately into
real database/sql machinery; table errors and cancellation are preservation
coverage. No production global seam is needed.

The doctor's fallback advice tests database FAILED first, then INCOMPLETE
in either component, then VERIFIED database with FAILED files, then
UNVERIFIED no-database with FAILED files, otherwise neutral advice. The
files-only no-database hint makes no recovery-point claim. Existing passing,
pending and legacy handling remains ahead of these fallback cases.

`VerifyResult.NotStarted` recognizes ErrBackupsUnlocked, ErrBackupsBusy and
ErrCheckStillRunning only with WriteNone. CLI, ticker and console report
that verification did not start, with the error's reason. Busy plus a
cancellation write still reports its actual outcome; error identity alone
cannot decide the wording. The console's production job calls
`reportBackupVerification`, so direct reporter cases use the same log site.
The CLI's no-barrier read-back lead is neutral ("its record reads now"),
since a failed veto may have left the old VERIFIED readable.

Regression cases and independent controls, not yet executed by the
edit-only worker, are recorded in the engineering log's round-12 entry.
The test teardown changes are in History-rules-build-ci-tests.md's round 12.


## B653 PR 1 round 13: component disproof, descriptor modes and guarded vetoes

`disproves` compares each component with its own prior state. FAILED over
VERIFIED is conclusive even while the other component is INCOMPLETE; the
latter component supplies no disproof of its own. The mixed database case
expires only the files phase's internal context, after real database damage
has been found, without stopping the verification caller (round 14), and
runs retention in a fresh process. The older genuinely
verified anchor must survive, and the intermediate failure must be removed.

The staged and vacuum permission changes use descriptors. `writeManifest` and
`writeFromHashed` chmod the still-open staged file before sync and close.
`vacuumInto` opens SQLite's output with no-follow semantics, then requires
a regular descriptor before chmod. Unix uses O_NOFOLLOW and O_NONBLOCK;
Windows opens the final reparse entry itself, with BACKUP_SEMANTICS so
directories, directory symlinks and junctions reach the non-regular refusal.
Only final-component symlink/reparse redirection of the permission change
is protected: replacement by another regular file or hard link, a parent
replaced by a link, and SQLite's own pathname VACUUM INTO write are outside
this guarantee. Root-run backup or restore over a tree an untrusted account
can rename is out of scope; no parent handle anchoring is added here.
The three per-call hooks replace the exact pathname before mode handling;
each regression asserts that the symlink target's MODE remains 0644.

`putVeto` is shared by the no-barrier disqualification (`vetoDisproved`)
and publication. Each bundle/root attempt checks the step and hold before
`writeVeto`, including its Lstat; there is no unguarded preflight lookup.
Only a failed bundle attempt reaches the root fallback, which checks again.
An already-existing veto or a created one is success, even when close or
ownership handling did not complete normally. Presence and cache stamping
are separate outcomes. Both give-ups are checked again before best-effort
sync and before the stamp; a skipped stamp says the record IS vetoed, with
the console's cached reading possibly retained until TTL expiry or a folder
change. A root veto creation itself changes the root's mtime. A bundle veto
does not. Both attempts failing is reported as "could not be vetoed";
give-up before all candidates were tried is "the veto could not be
confirmed", since an uninspected root may already hold one. Both callers
use the explicit unconfirmed flag, never an error-identity inference.
Either outcome skips the immediate prune.
These guards do not revoke a filesystem call that already passed its guard.
Recovery-INCOMPLETE admission and merging remain unchanged. Its round-13
post-rename stamp nevertheless checked the abandoned hold too, incorrectly
skipping recovery's stamp and turning its cache warning into a durability
failure; round 15 below separates those outcomes. Recovery that changes a
mixed record holding VERIFIED remains refused at the veto guard.

The direct caller tests inject step and hold give-up independently before
the first attempt, after a failed bundle, and after a created or existing
bundle or created root veto. They require exact lookup/create counts,
veto presence, an unsynced read-back and separate skipped-stamp wording.
They plant an old root stamp to require no change after bundle give-up.
The console regression exercises that resulting unstamped bundle state:
its list rejects VERIFIED immediately, its card retains the cached reading,
and forcing the cache's age beyond its TTL makes the card read the veto.
The cache test preserves an existing limitation, not a baseline-red claim.

`unsynced` is neutral evidence. A disproof, a successful verification whose
veto removal failed, an interrupted process, or a veto lookup error can
produce it. With no directory barrier, the doctor's package seam defaults
to fsutil.SyncsParentDir and, after FAILED-database advice, chooses
fresh-snapshot advice: the record
cannot be trusted or re-recorded here. Its tests cover both disproof and
successful checking with a leftover veto, and keep retry advice where a
barrier exists. The startup pass's in-place check takes a fresh snapshot
when ErrRecheckNotRecorded accompanies a FAILED component in its own
Found, including VERIFIED database / FAILED files. A leftover veto with
a passing check causes no capture across repeated starts, even with
retention off and veto removal persistently failing. A FAILED database
always triggers replacement whether or not recording succeeds. A subsequent
start skips the fresh verified database as before. No new wire fields or states are introduced.

## B653 PR 1 round 14: advice precedence, replacement evidence and unconfirmed vetoes

A FAILED database keeps the damaged-database advice even when the files
read INCOMPLETE (`unsynced`). The neutral no-barrier advice is selected
only afterward. `TestTheDoctorKeepsDatabaseDamageAdviceBesideUnsyncedFiles`
requires the damage warning, full-check command and advice to keep verified
snapshots, and rejects fresh-snapshot advice for this combination.

Startup's existing database-FAILED replacement remains unconditional on
recording. Only the additional `ErrRecheckNotRecorded` branch is narrowed:
its own `VerifyResult.Found` must contain a FAILED component, alongside
the existing vetoed-read-back requirement. The read-back
`Record` cannot supply that evidence, since a passing check whose initial
veto removal failed also reads unsynced. The real ticker tests run two
complete boot passes, waiting for the shared loop's next interval request
before cancelling. Retention is off so it cannot hide extra captures.
`TestStartupReplacesAVetoedSnapshotEvenWhenItsDatabasePasses` requires one
replacement across both starts; `TestStartupKeepsALeftoverVetoWithoutAddingSnapshots`
requires none with persistent veto-removal failure and VERIFIED findings.

`vetoPlacement.unconfirmed` is set only when give-up prevents an attempt
from starting. It is not inferred from ErrCheckGivenUp inside an attempt's
error. No filesystem call is added after give-up. Both `vetoDisproved` and
`publishVerdict` report "the veto could not be confirmed" when no presence
was established before that stop. Only two attempted, failed locations
justify "could not be vetoed". Neither permits a prune. The direct callers
and the no-barrier worker cover failed bundle/give-up with and without an
existing root veto; the latter still reads INCOMPLETE (`unsynced`). Exact
lookup and creation counts prove the root was not inspected by placement.
The direct callers also try and fail both locations with an error carrying
ErrCheckGivenUp, requiring definitive failure words despite that identity.

`SetFilesCheckIncompleteForTest(dir)` takes a resolved snapshot path, like
the other snapshot-specific seams. It expires a child context for that
snapshot's files check and gives its pacer that context, leaving the
VerifySnapshot caller live. Restore it only after callers and holds end.
The mixed fresh-process-prune fixture awaits the worker and requires
FAILED database / INCOMPLETE files with only ReasonDeadline, a vetoed
read-back and listing, the old verified anchor, and removal of the
intermediate failure. Restoring the either-INCOMPLETE early return in
`disproves` must break these assertions; cancelling the outer verification
is not a valid way to arrange the fixture.

Windows combines FILE_FLAG_BACKUP_SEMANTICS with
FILE_FLAG_OPEN_REPARSE_POINT when reopening the vacuum output. A directory,
directory symlink or junction reaches the descriptor's non-regular check
and says "vacuum output is not a regular file" rather than access denied.
The directory case needs no symlink privilege; the symlink case runs where
the OS permits creation, and the Windows junction fixture uses mklink /J.
All assert refusal and unchanged target mode.

The permission guarantee is limited to final-component symlink/reparse
redirection of staged and vacuum files' chmod. It excludes replacement by
another regular file or hard link, parent directories replaced with links,
and SQLite's own pathname-based VACUUM INTO write. Root-run backup or
restore over a tree an untrusted account can rename is out of scope. No
parent anchoring is added; the orchestrator owns the follow-up backlog item.
The existing deferred closes in both staged-file helpers already close
before removal, including on a chmod error; no leak fix is needed.

## B653 PR 1 round 15: recovery stamps and write durability

Round 13's post-rename cache-stamp guard checked `p.givenUp()`, including
the already-abandoned hold, so a recovery PENDING-to-INCOMPLETE write that
renamed and synced successfully returned `errCacheStampSkipped`.
`published.outcome` classified every written result with an error as
`WriteNotDurable`, making `Recorded` false even though this path never
entered `putVeto`.

Only the recovery publication registered after `publishOf` refuses admission
sets `publication.recovery`. Its post-rename stamp checks its own fresh
`p.given`; an ordinary publication still checks both step and hold.
The step is fresh because it is registered after abandonment, not because
recovery ignores later give-up: abandonment during recovery still ends that
step's signal. Veto creation, confirmation and removal always keep both
guards. Admission, rename guards and the bounded step's late-answer handling
are unchanged. `TestBothVetoCallersGuardEveryAttemptAndReportSkippedStamps`
continues to require no ordinary-publication stamp after hold-only give-up.

`published.outcome` treats a written record with only `errCacheStampSkipped`
as `WriteRecorded`, preserving the error for reporters. Wrappers and joins
of that warning alone have the same meaning; a joined sync or other failure
still means `WriteNotDurable`, an unanswered step still means
`WriteUnfinished`, and no warning turns an unwritten record into a write.
A skipped stamp is not a failed durability barrier. The console can still
retain its old reading until its cache expires or the backups folder changes,
which CLI and ticker retain as a separate warning.

Recovery over a mixed record remains deliberately limited: if either stored
or merged component is VERIFIED, `putVeto` must confirm a veto before the
record changes. The abandoned hold refuses that attempt before lookup,
even if a veto already exists. No recovery record is written, its outcome
is `WriteFailed` and `Recorded` false, and the error says the veto could not
be confirmed. The record and any existing veto stay as they were; read-back
still observes that veto. This is not a restoration of all recovery writes.

`TestRecoveryPublicationSeparatesItsCacheStampFromDurability` drives the
real worker through abandonment at the existing after-check seam and checks
a live recovery's planted root stamp, a fresh step given up at the existing
sync seam, sync failure alone and beside skipped stamping, and mixed records
with and without an existing veto. It requires no prune or post-abandonment
veto lookup and checks write outcome, error identity and read-back.
`TestACacheWarningNeverHidesAPublicationFailure` pins nested error mapping;
`TestTheReportersKeepARecordedRecoveryAndItsCacheWarning` pins both reporters.
The four earlier regression cases also reject a skipped-stamp warning for
a live recovery. Restoring only the post-rename guard to `p.givenUp()` must
fail all four on that new assertion even while the warning-only outcome
mapping remains fixed; with both production changes reverted, their original
recording/reporting assertions fail too. No new test seam is needed.

## B826 — a restore holds the lock of its snapshot's folder (2026-11-12)

- **…and a restore takes that lock in the folder that holds its snapshot, where the snapshot resolves, from before it touches its destination, a player seal it completes there included, until it returns (the store's lifetime lock, its file and the data dir where missing come first, B653 PR 2a, and nothing else of the destination is made before the source's lock; `backup.holdSource`, the data dir's lock before it, bridge.yaml's inside it; backlog B826): its admission asks this process's marks first by the spelling given, no filesystem asked (`backup.SourceStillHeld`), then resolves the snapshot, asks the resolved folder's marks, takes its lock within `RestoreOptions.LockWait` (bridge restore's `verifyCmdLockWait`, after the prompt, never across it), removes a marker a process that ended left there, and reads the manifest again under it (`ErrSnapshotGone`), all on a worker under a hold of the folder (`newRestoreHold`) that the restore waits for until its context ends or that wait and `watchdogSlack` pass, and `StopWriteBound` more; a worker given up keeps no lock it takes late, though an open of the lock file under way may still make that file (as root, with the folder's owner) and a stale marker's removal under way may still finish, and one given up while it holds the lock marks the folder as a restore's (`StuckCheck.Restore`), in this process and beside the lock, until it has let the lock go, its marker written only once that removal has ended (`hold.clearStale`, `markStuckAfter`); a context that ends as the hold is handed over still refuses the restore, and once its writes begin nothing stops it; its let-go is bounded (`hold.release`), the folder marked in this process past `releaseBound` until the unlock, the close and this process's holder of the folder are let go; every folder alike, a copy's included (the lock file made where missing), refused, nothing restored, while a check, a prune or a restore that did not end holds it (`ErrCheckStillRunning`, a `StillRunningError` naming which: the doctor, the ticker and every command name a restore's and say the bridge restore that runs it ends it), past the wait (`ErrBackupsBusy`), or where no lock can be had or made (`ErrBackupsUnlocked`: no locks kept, read-only media, a folder this user cannot write), in bridge backup --verify's words, exit 1; and bridge restore looks at the snapshot before its prompt, once its config, the data dir's lock, the store's lifetime lock and the restore's journal have been taken and asked (B653 PR 2a), bounded alike (`backup.CheckRestoreSource`: the resolved folder's marker counted only while another open holds its lock); and the restore reads the snapshot where it resolves and names it as it was given it (bridge restore's argument, cleaned: `CleanSnapshotPath`), every path below it in a read's error spelled below that path (`spelledAsGiven`, its chain kept), a refusal by a hold given up naming the snapshot so and the hold by its own name (`heldRefusal`)** (2026-11-12, backlog B826; the review of B653 PR 1's third round; round 2, the reviews of #1452 and of its brief; round 3, CI on its merge with main, Windows' 8.3 temporary folder). **Don't make anything of the destination before the source's lock but the store's lifetime lock, its file and the data dir where missing, or let the restore write once it has answered, take a missing lock file for a copy, resolve a spelling this process's marks name, hold the lock across the prompt, wait for the lock or read the snapshot before the prompt on the command's own goroutine, count a marker beside a lock nobody holds, let a stale marker's removal take a restore's marker away, drop a restore's mark before its unlock has ended, name a restore's hold as a check that a restart of the bridge ends, read the snapshot through the path it was given once it has resolved it, name the snapshot in a restore's words where it resolves, or rebuild an error from its text to change its words.** `TestARestoreRefusesASnapshotAGivenUpCheckHolds`, `TestARestoreRefusedByTheSpellingItIsGivenResolvesNothing`, `TestARestoreRefusesASnapshotAnotherProcesssCheckHolds`, `TestARestoreWaitsForTheSnapshotsLockWithinItsWait`, `TestARestoreHoldsTheSnapshotsLockThroughItsCopies`, `TestARestoreLocksALiveFolderThatHoldsNoLockFileYet`, `TestAStandaloneCopyIsRestoredUnderItsOwnFoldersLock`, `TestARestoreThroughALinkTakesTheLockOfTheFolderItLeadsTo`, `TestARestoreTakesTheLockOfABackupsFolderReachedThroughALink`, `TestARestoreFromTheInstallsOwnBackupsFolderCompletes`, `TestARestoreClearsAMarkerItsHolderLeftBehind`, `TestASnapshotPrunedWhileTheRestoreAskedIsRefusedBeforeTheDestinationIsTouched`, `TestARestoreWhoseFolderCanHaveNoLockIsRefused`, `TestARestoreWhoseSourceDoesNotAnswerIsRefusedWithinItsBound`, `TestAGivenUpRestoreThatHoldsTheLockMarksTheFolderUntilItLetsGo` (Unix), `TestTheStaleMarkersRemovalNeverTakesAwayARestoresMarker`, `TestARestoresMarkStandsUntilItsUnlockEnds`, `TestAStuckMarkSaysWhatHoldsTheFolder`, doctor's `TestTheBackupCheckLineNamesWhatHoldsTheFolderAndWhatEndsIt`, `TestBridgeRestoreSaysWhyTheSnapshotsFolderRefusedIt`, `TestBridgeRestoreRefusesBeforeItsPromptWhileAHoldGivenUpHoldsTheSnapshot`, `TestBridgeRestoreRefusesASnapshotPrunedWhileItAsked`, `TestBridgeRestoreAnswersAStalledSnapshotWithinItsBoundBeforeItsPrompt` (Unix), `TestBridgeRestoreAsksTheMarkerAgainstTheLockBeforeItsPrompt`, `TestTheCommandsSayWhatEndsARestoreThatHoldsTheSnapshots`, `TestARestoreNamesTheSnapshotAsItWasGiven`, `TestARestoreReadsTheSnapshotItLocked`, `TestTwoSpellingsOfASnapshotsFolderShareItsLock`, `TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven`, `TestARestoreRefusedPastTheStopOfItsWaitNamesTheSnapshotAsItWasGiven`, `TestARestoreRefusedForAnotherRestoreNamesItselfAndThatRestore` (Unix), `TestTheRestoresWordsSpellTheSnapshotAsItWasGiven` and `TestBridgeRestoreNamesTheSnapshotAsItWasTypedBesideARestoreThatHoldsIt` pin it. → History-rules-cli-serve.md
- **…and a restore takes that lock in the folder that holds its snapshot, where the snapshot resolves, from before it touches its destination, a player seal it completes there included, until it returns (`backup.holdSource`, the data dir's lock before it, bridge.yaml's inside it; backlog B826): its admission asks this process's marks first by the spelling given, no filesystem asked (`backup.SourceStillHeld`), then resolves the snapshot, asks the resolved folder's marks, takes its lock within `RestoreOptions.LockWait` (bridge restore's `verifyCmdLockWait`, after the prompt, never across it), removes a marker a process that ended left there, and reads the manifest again under it (`ErrSnapshotGone`), all on a worker under a hold of the folder (`newRestoreHold`) that the restore waits for until its context ends or that wait and `watchdogSlack` pass, and `StopWriteBound` more; a worker given up keeps no lock it takes late, though an open of the lock file under way may still make that file (as root, with the folder's owner) and a stale marker's removal under way may still finish, and one given up while it holds the lock marks the folder as a restore's (`StuckCheck.Restore`), in this process and beside the lock, until it has let the lock go, its marker written only once that removal has ended (`hold.clearStale`, `markStuckAfter`); a context that ends as the hold is handed over still refuses the restore, and once its writes begin nothing stops it; its let-go is bounded (`hold.release`), the folder marked in this process past `releaseBound` until the unlock, the close and this process's holder of the folder are let go; every folder alike, a copy's included (the lock file made where missing), refused, nothing restored, while a check, a prune or a restore that did not end holds it (`ErrCheckStillRunning`, a `StillRunningError` naming which: the doctor, the ticker and every command name a restore's and say the bridge restore that runs it ends it), past the wait (`ErrBackupsBusy`), or where no lock can be had or made (`ErrBackupsUnlocked`: no locks kept, read-only media, a folder this user cannot write), in bridge backup --verify's words, exit 1; and bridge restore looks at the snapshot before its prompt, bounded alike (`backup.CheckRestoreSource`: the resolved folder's marker counted only while another open holds its lock), its manifest's read asked again on the command's context while Windows refuses it for a moment (`atomicwrite.ReadWithRetryCtx`: five attempts, 750 ms of scheduled waits), a refusal past them `ErrSnapshotBusy`, which bridge restore says is busy and to run it again in a moment, exit 1, never "not a recognized snapshot directory" (exit 2), and a stop in that wait, or one that has ended the context once the look finds nothing wrong, its context's error, neither refusal; a newer schema is `ErrNewerSnapshot`, the version read alone before the whole decode, by the function the restore asks too (`sourceManifest`); a lookup or a read that fails is `ErrNotASnapshot` only where it shows that no snapshot is there (nothing there, something on the path that is no folder, a folder in the manifest's place), and otherwise its cause (`lookFailed`), that cause and the newer schema's refusal naming the snapshot as given, exit 1; and the restore reads the snapshot where it resolves and names it as it was given it (bridge restore's argument, cleaned: `CleanSnapshotPath`), every path below it in a read's error spelled below that path (`spelledAsGiven`, its chain kept), a refusal by a hold given up naming the snapshot so and the hold by its own name (`heldRefusal`)** (2026-11-12, backlog B826; a review of B653 PR 1's third round; round 2, the reviews of #1452 and of its brief; round 3, CI on its merge with main, Windows' 8.3 temporary folder; B898 PR 2, 2026-11-15, the busy manifest; B871, 2026-12-25, a newer schema, a failed read and a lost stop). **Don't touch the destination before the source's lock or let the restore write once it has answered, take a missing lock file for a copy, resolve a spelling this process's marks name, hold the lock across the prompt, wait for the lock or read the snapshot before the prompt on the command's own goroutine, answer a manifest busy past its read's retries, a stop in their wait, a newer schema, or a failed lookup or read that does not show an absence, as no snapshot, let the prompt come once the context has ended, decode a manifest whole before its version is read, count a marker beside a lock nobody holds, let a stale marker's removal take a restore's marker away, drop a restore's mark before its unlock has ended, name a restore's hold as a check that a restart of the bridge ends, read the snapshot through the path it was given once it has resolved it, name the snapshot in a restore's words where it resolves, or rebuild an error from its text to change its words.** `TestARestoreRefusesASnapshotAGivenUpCheckHolds`, `TestARestoreRefusedByTheSpellingItIsGivenResolvesNothing`, `TestARestoreRefusesASnapshotAnotherProcesssCheckHolds`, `TestARestoreWaitsForTheSnapshotsLockWithinItsWait`, `TestARestoreHoldsTheSnapshotsLockThroughItsCopies`, `TestARestoreLocksALiveFolderThatHoldsNoLockFileYet`, `TestAStandaloneCopyIsRestoredUnderItsOwnFoldersLock`, `TestARestoreThroughALinkTakesTheLockOfTheFolderItLeadsTo`, `TestARestoreTakesTheLockOfABackupsFolderReachedThroughALink`, `TestARestoreFromTheInstallsOwnBackupsFolderCompletes`, `TestARestoreClearsAMarkerItsHolderLeftBehind`, `TestASnapshotPrunedWhileTheRestoreAskedIsRefusedBeforeTheDestinationIsTouched`, `TestARestoreWhoseFolderCanHaveNoLockIsRefused`, `TestARestoreWhoseSourceDoesNotAnswerIsRefusedWithinItsBound`, `TestAGivenUpRestoreThatHoldsTheLockMarksTheFolderUntilItLetsGo` (Unix), `TestTheStaleMarkersRemovalNeverTakesAwayARestoresMarker`, `TestARestoresMarkStandsUntilItsUnlockEnds`, `TestAStuckMarkSaysWhatHoldsTheFolder`, doctor's `TestTheBackupCheckLineNamesWhatHoldsTheFolderAndWhatEndsIt`, `TestBridgeRestoreSaysWhyTheSnapshotsFolderRefusedIt`, `TestBridgeRestoreRefusesBeforeItsPromptWhileAHoldGivenUpHoldsTheSnapshot`, `TestBridgeRestoreRefusesASnapshotPrunedWhileItAsked`, `TestBridgeRestoreAnswersAStalledSnapshotWithinItsBoundBeforeItsPrompt` (Unix), `TestBridgeRestoreAsksTheMarkerAgainstTheLockBeforeItsPrompt`, `TestTheCommandsSayWhatEndsARestoreThatHoldsTheSnapshots`, `TestARestoreNamesTheSnapshotAsItWasGiven`, `TestARestoreReadsTheSnapshotItLocked`, `TestTwoSpellingsOfASnapshotsFolderShareItsLock`, `TestEveryAdmissionRefusalNamesTheSnapshotAsItWasGiven`, `TestARestoreRefusedPastTheStopOfItsWaitNamesTheSnapshotAsItWasGiven`, `TestARestoreRefusedForAnotherRestoreNamesItselfAndThatRestore` (Unix), `TestTheRestoresWordsSpellTheSnapshotAsItWasGiven`, `TestBridgeRestoreNamesTheSnapshotAsItWasTypedBesideARestoreThatHoldsIt`, `TestTheLookBeforeThePromptReadsABusyManifestAgain`, `TestTheLookBeforeThePromptReadsPastAHoldThatSharesNothing` (Windows), `TestBridgeRestoreSaysASnapshotItFoundBusyIsBusy`, `TestTheLookBeforeThePromptSaysAStopAndAFailedRead`, `TestRestoreRefusesSchemaMismatch` and `TestBridgeRestoreSaysWhatIsWrongBeforeItAsks` pin it. → History-rules-cli-serve.md

The problem (Codex's fourth finding on B653 PR 1's third round, #1444, in
code that PR did not change): `restoreCmd` entered `RestoreWithOptions`
holding only the destination's data-dir lock. A restore of install A's
snapshot, named in A's backups folder, into a stopped install B went on
while A's `bridge serve` still held a check given up (`ErrCheckGivenUp`)
with that snapshot's files open, and nothing kept A's prune from removing
the snapshot under the copies. The prune already refused in that state
(`stuckBy`); the restore took no lock of its source's folder and read no
mark. Red on main through the real path: a verification of A's snapshot
given up past its deadline, its check parked where SQLite opens the
snapshot's database, and the restore of that snapshot into B answered nil
and wrote every one of B's files beside it.

**Where the lock is taken.** At the top of `RestoreWithOptions`, the one path
every restore takes, before `completePlayerSeal`, which can write the
destination's markers, and before anything else touches the destination;
held until the restore returns, through the manifest's read, the player's
files and every copy. Rejected: the lock in `restoreCmd` alone, which misses
every other caller, and a lock taken after the seal's completion, which would
already have changed B. Since B653 PR 2a the store's lifetime lock comes
first (`holdRestoredStore`: the data dir made where missing, the lock's
file, the exclusive hold, and the restore's journal asked under it, so an
unfinished restore refuses before the snapshot is looked at); nothing else
of the destination is made before the source's lock.

**Which folder, in verification's order.** This process's marks by the
spelling given first, which asks no filesystem (`SourceStillHeld`: the
folder is the parent of the spelling made absolute against the directory the
process started in, so `.` inside a snapshot names its folder); then the
snapshot resolved as a verification resolves it (`resolveSnapshotIn`), which
can hang on the very mount a check was given up on; then the resolved
folder's marks. Rejected: resolving first, which a spelling the marks name
would wait on, and, without resolving at all, taking a link elsewhere
(`/tmp/x` leading to `/dataA/backups/<snap>`) for a copy beside the link.

**A copy of a snapshot.** Copies stay restorable (the restore's own refusals
advise restoring from a copy), and nothing tells a copy from a live backups
folder for certain: the manifest records no folder (`verify_paths.go`), and a
live folder holds no lock file before its first verification, claim or prune
(a capture takes no backups lock), so a missing lock file is no mark of a
copy. The rule: every folder is locked alike, the lock file made where it is
missing (`fsutil.OpenLockFile`, which as root gives it the folder's owner, so
the service can still open it). Where no lock can be had (a filesystem that
keeps none) or made (read-only media, a folder this user cannot write), the
restore is refused, `ErrBackupsUnlocked` in a restore's words
(`sourceUnlockedError`, whose text is never the verification's), and bridge
restore says to copy the snapshot's folder to a local disk and restore from
the copy. Rejected: an unlocked restore wherever no lock file stands (it
takes a live folder before its first check for a copy); a copy mode on the
CLI (an operator's word that nothing checks, which removes the protection
exactly where the operator is wrong); a folder named `backups` taken for a
live one (a backups folder can be a link to a folder named otherwise, and a
copy can sit in a folder named so). Its cost: a `.backups.lock` left beside a
copy, and a copy on read-only media refused until copied.

**Stalls.** The lock's wait bounds its polling for contention alone: the
resolution, the lock file's open and the read of a marker beside a lock
another process holds are synchronous, and so, once the lock is held, are the
removal of a marker left there and the manifest's read; each can hang on a
mount that stopped answering. So the whole admission runs on a worker of its
own under a hold of the folder (`holdSource`, `newRestoreHold`), which the
restore waits for until its context ends or the lock's wait and
`watchdogSlack` have passed, then `StopWriteBound` more, as a verification's
caller does (`awaitSourceWorker`); past that it is refused, nothing restored,
and the hold is given up, its context ended. A worker given up keeps no lock
it takes late: a resolution that answers late takes none, and a try that
takes the lock late lets it go at once, `lockBackupsWith` asking the context
after the try (the hand-over, which a worker given up finds closed, lets go of
one taken just before). It may still touch the snapshot's folder, never the
destination: an open of the lock file under way as the restore gave up may
make that file afterwards, as root with the folder's owner, and a removal of
a stale marker under way may finish. Neither is atomic with the give-up, and
neither is made so.

A worker given up before it holds the lock marks nothing (the hold is
`markless` until then): it holds nothing a mark would say it holds, though an
open, a marker's read or a try under way keeps this process's holder of the
folder until it answers. One given up once it holds the lock marks the folder
as a restore's (round 2, Codex's P2 on #1452), naming the step it was in
(`hold.enter`: the stale marker's removal, or its read of the snapshot), in
this process and in the marker beside the lock (`StuckCheck.Restore`), until
the worker, its step answered, sees the give-up and lets the lock go, removing
the marker before it unlocks. Another restore, a prune and a verification
there are then refused at once in a restore's words. Red on round 1, where the
worker given up kept the lock with no mark, and each of them waited its lock
wait out and answered `ErrBackupsBusy`. The marker is written only once a
stale marker's removal under way has ended (Codex's finding 3 on the brief):
the give-up's check and the removal's registration are one section of the
hold's lock (`hold.clearStale`), and the marker's write waits for the removal
on a goroutine of its own (`markStuckAfter`), so the removal, once it answers,
takes the stale marker away and never the restore's, and a removal not yet
begun at the give-up is skipped. Nothing that refuses waits on the folder.

The destination is written on the restore's own goroutine alone, after the
worker has handed the lock over, so nothing is written there once the restore
has answered and bridge restore has let the data dir's lock go. Admission and
writing differ: a context that ends as the hold is handed over still refuses
the restore, the lock let go; once its writes begin the context no longer
stops it, since a restore stopped between its writes would leave the install
half restored. Its tenure is not bounded as a hold's steps are: a restore is a
command of its own, whose end, however it comes, lets the kernel's lock go.
Its let-go of the lock is bounded (`hold.release`, `releaseBound`): past it
the restore answers, and the folder stays marked in this process, naming the
restore, until the unlock, the close and this process's holder of the folder
are let go (`keepMarkUntil`, and `hold.drop` on a goroutine of its own); no
marker is written then, the lock being let go (Codex's finding 4 on the brief:
round 1's `letGoWithin` answered with the unlock still under way and no mark).

**A marker its holder left.** `lockBackupsWith` leaves a crashed checker's
`.check-still-running` to its caller; a verification, a claim and a prune
clear it once they hold the lock, and so does the restore, or another process
waiting for the lock would read a dead checker as still running for as long
as the restore runs.

**The prompt's window.** `restoreCmd` reads `manifest.json` before its
prompt (`LooksLikeSnapshotDir`), and a prune can remove the snapshot while
the prompt waits, or while the restore waits for a prune's lock. Under the
lock, before the seal's completion, the restore reads the manifest again and
refuses a snapshot no longer there (`ErrSnapshotGone`) or no longer one, the
destination untouched, its incomplete seal included; main completed the seal
first, wrote `player-initialized`, and only then failed on the read.
Rejected: holding the lock across the prompt, which holds the serving
bridge's verifications up for as long as the prompt waits (each waits
`AutoLockWait`, then leaves its snapshot unverified) and its prunes skipped.
Before its prompt bridge restore looks at the snapshot bounded as the
admission is (`CheckRestoreSource`; round 2, Codex's P2 on #1452: round 1's
first read, `LooksLikeSnapshotDir`, ran on the command's own goroutine, and a
fresh command sees none of a serving bridge's marks): this process's marks
first, then on a worker the resolution, the marker beside the lock of the
folder the snapshot resolves into, counted only while another open holds that
lock (`StuckCheckOf`; Codex's finding 1 on the brief: a marker beside a lock
nobody holds is one a process that ended left, which refuses nothing and
which the restore removes once it holds the lock), and the manifest. A folder
that does not answer is refused within that bound, in the admission's words,
before any prompt; the lock it tries, to ask its question, it lets go at once.

**Lock order.** The data dir's lock (`restoreCmd`), then the snapshot's
folder's, then bridge.yaml's (`config.LockFile`), let go the other way. No
path takes `server.lock` or bridge.yaml's lock inside a backups lock:
`owner.go`, `verify.go` and `finish.go` take neither, and a capture takes
`server.lock` (its seal completion, its adoption) before any backups lock.
The common self-restore, `bridge restore /dataA/backups/<snap>` into
`/dataA`, takes `/dataA/server.lock` and then `/dataA/backups/.backups.lock`,
this process's holder of the folder (`folderToken`) taken and given back at
the restore's end.

**The words.** Each kind in `verifyCmd`'s words and with its exit code, 1:
a check or a prune that did not end (restart the bridge that keeps those
snapshots, or stop the `bridge backup --verify` that runs it), another holder
past the wait (run it again once it ends), no lock to be had (copy the
snapshot to a local disk). A snapshot gone says it was there when the command
read it. A restore that did not end is named a restore wherever it is met
(round 2, Codex's finding 2 on the brief): its error is a `StillRunningError`
whose check says so (`StuckCheck.Restoring`, `What`, `HeldByRestore`), and the
doctor's `backup-check` line, the ticker's reason for taking no snapshot, the
words of a prune it skipped, bridge backup --verify and bridge restore each
name it, and say that the bridge restore command that runs it ends it, never a
restart of the bridge, which runs none. The sentinel's own words name a
verification, a prune or a restore. The field is `omitempty`: a marker written
before it holds none and reads as it always did, and an older bridge passes
over it in a restore's marker and names it its snapshot's verification, the
step's words saying what it was doing.

**The snapshot's name in the words** (round 3; CI on 75aedb53, the round's
merge with main). Round 1 read the snapshot where it resolves, in the folder
whose lock it holds, and from the lock on named it there too:
`RestoreWithOptions` replaced the path it was given with the resolved one
(`snapshotDir, m := src.snap, src.m`), so every message after it named the
resolved path. Windows gives CI's temporary folder in its 8.3 spelling
(`C:\Users\RUNNER~1\…`), which resolves to the long one, and
`TestRestoreRefusesAPlayerUUIDThatIsNotOneUUIDBeforeWritingAnyFile` (its ten
subtests) and `TestARestoreRefusesAPlayerUUIDThatIsNotOneUUIDAndSaysWhatToDo`
failed every run: the refusal did not name the copy the test gave. A temporary
folder reached through a link fails the same way anywhere (macOS's `/var`; on
Linux with TMPDIR through a symlink, `TestRestoreRefusesANamedPipeForThePlayerUUIDAtOnce`
too). The rule: the resolved path stays for what it protects, the lock of the
folder that really holds the snapshot and every read under it; the words name
the snapshot as the restore was given it, bridge restore's argument cleaned
(`CleanSnapshotPath`), as before B826. The admission's refusals name the given
path themselves. A read's error names a path below the resolved snapshot, and
`spelledAsGiven` gives it words with each such path spelled below the given
one, as `filepath.Join` spells it, keeping the error itself for `errors.Is`
and `errors.As` (`givenSpelling.Unwrap`), so `sayRestoreRefusal`'s advice and
`HeldByRestore` read the chain as before; every error `RestoreWithOptions`
answers once admitted passes through it (`sourceHold.asGiven`, deferred).
Where the snapshot resolves follows the path given only in a failed call's own
words: the lock's file, in the folder the snapshot resolves into, and a lookup
that found the snapshot gone, which names where the link led. A refusal by a
hold given up names the snapshot requested by its path and the hold by its own
name (`heldRefusal`): its snapshot's folder name, as the marker beside the lock
holds it for every process (`StuckCheck.Snapshot`), which names no path.
Naming the holder's own spelling would need its path in the marker, so the
marker is unchanged. Rejected: reading through the given spelling again, since
a link repointed once the lock is held would hand the restore another snapshot
than the one locked (`TestARestoreReadsTheSnapshotItLocked`); and rebuilding an
error from its text, which drops the chain the CLI chooses its advice by.

The inventory, each site at this round's commit and what it names:

- Admission, `internal/backup/restore_source.go`: a hold given up in this
  process by the spelling given, :216 (`SourceStillHeld`), by the folder the
  snapshot resolves into, :322, another process's by its marker beside the
  lock it holds, :428, and the same before bridge restore's prompt, :405
  (`CheckRestoreSource`), each through `heldRefusal`: the snapshot as given
  and the hold by its own name (was: the hold alone). The lock held past the
  wait, :430: the snapshot as given (was: the resolved folder). No lock to be
  had there, :464 (`sourceUnlockedError`), and the lock's file failing
  otherwise, :438: the snapshot as given, then the lock file's call where it
  resolves (was: the resolved folder). The snapshot's lookup failing otherwise,
  :319: the snapshot as given, then the lookup's words (was: the lookup's
  words alone). The manifest gone once the lock is held, :355, and not reading,
  :357, both respelled at :352, and before the prompt, :409: the manifest below
  the snapshot as given (was: where it resolves). Unchanged: the snapshot gone
  at its lookup, :317, or at the lock, :436 (`snapshotGone`: the snapshot as
  given, then the lookup's words); a schema not supported, :359 (no path, as on
  main; since B871 a newer one's refusal names the snapshot as given); the
  restore stopped, :273, :325, :338 and :432 (`sourceStopped`), and
  its folder not answering past its bound, :265 and :393
  (`sourceExpiryError`): the snapshot as given.
- Once admitted, `internal/backup/backup.go`, each through :551
  (`src.asGiven`): a player-uuid that does not hold one UUID, :1692 (the CI
  failure), or does not read, :1695; a console account that does not read,
  :1669; a DSD state that does not read, :621; a snapshot file's stat, :703;
  bridge.yaml's read, :723; and a copy's source, :775: the file below the
  snapshot as given (was: where it resolves; a destination's path unchanged).
  `internal/backup/player_reservation.go`: a listed reservation that does not
  read, :104, and the check for an unlisted one, :133: likewise. Unchanged, no
  snapshot path: a console account that does not parse, :1673, or changed
  during the restore, :743; its write, :746 (the destination);
  `restoreMigrationHeld`, :819; `playerFilesNeedABarrier`, :922; and
  `player_reservation.go`'s :112, :129, :157 and :204, which name files by
  name alone.
- The given-up mark's words, unchanged: `internal/backup/stuck.go`:85
  (`What`), the doctor's backup-check line (`internal/doctor/backups.go`:66)
  and the marker (`internal/backup/hold.go`:241) name a restore's hold by the
  name it took at the lock (`restore_source.go`:332, its snapshot's folder name
  where it resolves).
- bridge restore, `cmd/bridge/backup.go`, unchanged: a path that holds no
  snapshot, :445, and the prompt, :486, name the argument cleaned;
  `sayRestoreRefusal`, :541 to :548, and :449 and :523 print the refusal's
  words above, the advice chosen through its chain.

Forty-nine sites: twenty whose words changed, twenty-nine that named the
snapshot as given already or name no path in it.

The record is in `ops/engineering-log.md`, 2026-11-12, B826.

## B884 — the bridge's own files inside a library root (2026-11-13)

- **bridge init, bridge doctor and serve warn, and never refuse, where the config file or the data directory lies inside a library root or is one, from one check that touches nothing (`config.LayoutOf`), and say the layout's fact (a data directory that is the root it names adding that this root serves nothing: the bridge's own data directory is never served as library content, B1464) and then its hazard, and nothing else** (2026-11-13, backlog B884; round 4, 2026-11-17; B1464, 2026-12-22). **Don't let the check stat, resolve or open anything or call what may, compare by a string prefix, refuse a layout, give a healthy layout a doctor line, let init say it twice, say on any surface what to do about a layout, or name a path in serve's line or log it after the roots' check (`serveOpts.rootsCheck`); and don't move `upscale.variantsDir`'s or `upscale.tempDir`'s refusal onto it: they resolve links on purpose.** → History-rules-cli-serve.md

*The hazard.* A library root is often a network or removable mount, and while
one stops answering, a stat of anything under it waits in the kernel for as
long as the mount does, with nothing to cancel it. `bridge doctor`, `bridge
status` and `bridge serve` read their own files first: the config file, and
the data directory (the database, the install marker, the player's storage,
the tokens). B650 bounded every step of the doctor that touches a root, but
these are the commands' own files, which every one of them must read, so a
config file or a data directory inside a root takes them all down with the
mount. Nothing said so: Validate checks `upscale.variantsDir` and
`upscale.tempDir` against the roots, through `fsutil.IsUnderAny`, which
resolves every root (a touch a dead mount can hold itself), and nothing
checked the data directory or the config file. The whole fix is about eight
places (backlog B884); this step makes the layout visible.

*The check* (`internal/config/layout.go`). One predicate: is path P inside, or
equal to, root R. Both are made absolute as Load makes them, against the
config file's directory (`ResolvePath`'s rule: an absolute path cleaned, a
relative one joined to that directory, Windows' joins included, so a path
rooted with no drive, `\data`, and one relative to another drive, `D:data`,
land where `filepath.Join` puts them), then compared by their names below
their volumes, never as strings: `/music2` is not inside `/music`. The check
takes an explicit OS and parses its forms itself (`pathForms`): POSIX's, one
root and the slash, names compared byte for byte; and Windows', volume names
(a drive letter, a UNC share, a device path), both slashes, a device path of
a drive or a share read as that drive or share (`\\?\C:`, `\\.\C:`, `\??\C:`,
`\\?\UNC\host\share`), and names compared without regard to case, each
character of the Basic Multilingual Plane upper-cased by Unicode's simple
mapping, as NTFS's table maps a code unit (so the Kelvin sign is not k). The
forms are a port of go1.27.3's own IsAbs, Clean (its postClean included, and
the lazy buffer that postClean reads past what was written, as Go's does),
Dir and Join; the production wrapper, `LayoutOf`, passes runtime.GOOS, and the
table runs every OS's forms on any host. Proved three ways: the table, hand
written; `TestTheLayoutsFormsAreThisHostsFilepath`, which holds the port to the
host's own filepath and to `ResolvePath` (POSIX on Linux and macOS, Windows'
on the windows leg); and, on the Linux test host, a scratch copy of the port against Go's
Windows source compiled on Linux (the record has the run). It touches
nothing: no stat, no link resolved, no open, so a root whose mount does not
answer cannot hold it. `TestTheLayoutCheckRunsOnStringsAlone` reads
layout.go's source and refuses any import but runtime (GOOS alone), strconv,
strings, unicode and unicode/utf8, and any call but a builtin, a function or
method the file declares, strings.Builder's, and those packages' own; it
fails on the import and on the call, whatever the answer.

*What it does not see.* What it does not resolve: a layout joined only
through a symbolic link, a Windows junction or short name, a bind mount, or a
case a macOS volume folds (darwin compares as POSIX does: whether a volume
folds case is the volume's to say, and asking it is a touch), and Windows'
own trimming of a name's trailing dots and spaces, which Load does not do
either. `TestALayoutJoinedOnlyThroughALinkIsMissed` says so with a real link.

*The words.* Two sets, `InstallLayout`'s, and each says the layout's fact
and then its hazard, and nothing after it (round 4). The fact names the
config file and the data directory, each with the first root in
libraryRoots order that holds it, "is inside" that root, or "is" it where
the file is that root itself, the two in one clause only where one root
holds both inside it: "the config file and the data directory (dataDir) are
inside library root libraryRoots[0]"; "the config file is inside library
root libraryRoots[0], and the data directory (dataDir) is library root
libraryRoots[1]"; "the data directory (dataDir) is library root
libraryRoots[0]". A root can name the config file itself: Load takes it
(Validate asks only that a root is not empty, and leaves its being a
directory to `CheckLibraryRootsAccessible`, which serve runs after its
line), and the words say "the config file is library root libraryRoots[0]".
The hazard is one sentence, `layoutRisk`: "a library root is often a mount,
and while one stops answering, every bridge command that reads what is
inside it waits on it, serve, doctor and status among them". The CLI's
words (`Summary(true)`, `Hint`, `Warning`: bridge init's line, which adds
the one period that ends it, and both doctors' line and hint, the hint the
hazard alone) name each by its path, the root beside its place in
libraryRoots: B505's rule takes a path the operator configured
(`LibraryRootError` and init's directory errors name the path the operator
must find and fix), and the doctor's library-roots and data-dir lines print
paths already. The journal's (`JournalLine`) name each by its setting alone
(the config file; the data directory (dataDir); library root
libraryRoots[i]), as every line about the config there does.

*Where each surface says it.* bridge init, on stderr, once, for the layout it
actually wrote (the roots it saved, a public rewrite's kept roots included,
which its preflight deliberately does not grade, `namedRoots`) or kept (the
kept config's own data directory and roots as its file says them,
`priorInstallFile`, whatever the run named; a config that does not read names
none), after the save or at the keep. Its preflight carries no such line
(`initPreflightDeps` leaves `doctor.Deps.InstallLayout` nil), so a run says it
once whether the preflight runs or `--skip-doctor` passes it. bridge doctor
and the console's doctor carry a new warn-only line, install-layout, right
after data-dir (`doctor.Deps.InstallLayout`, from `doctorInstallLayout` in
`buildDoctorDepsWith`, for a config that loads), omitted where neither file
lies inside a root, so a healthy report is byte for byte what it was, and
skipped on a managed bridge (`Deps.Managed`): its files are the host's to
move, and its reader has no shell to move them with (the rule on advice that
needs a shell, `config-lifecycle.md`). A line of its own rather than a warn
on data-dir, which keeps its fails and their words: a data directory that is
a regular file inside a root fails data-dir as before, the layout's warn
beside it. The console's doctor builds its Deps from the config it loads at
each run, so a root added through POST /api/roots is in its next report.
serve logs one Warn at each start, right after the config's own refusals and
before its roots' check (`CheckLibraryRootsAccessible`) and the data
directory's preparation, though not before every touch of a root: Load has
validated a non-empty `upscale.variantsDir` or `upscale.tempDir` through
`fsutil.IsUnderAny`, which resolves the roots, before it (round 3). A root
added while serve runs is the doctor's to say. No surface refuses: an
install keeps working whatever its layout, but for a library root that is
the data directory, which serves nothing (B1464, at the end of this entry).

*What it leaves.* `upscale.variantsDir` and `upscale.tempDir` keep their
refusals through `fsutil.IsUnderAny`, and should not follow: a refusal there
keeps writes out of a root, and a lexical check would let a link into a root
through (a review's Major on PR D1, why the resolution is there). Of the
other callers of `fsutil.IsUnderAny`, none should either: each decides a
write, a read, an unlink or a refusal, where a link must be seen through
(the record lists them). Not checked here: tlsCertPath and tlsKeyPath,
autocert.cacheDir, the log file. The rest of B884's places, bounding the
commands' own reads, are its later steps.

*Round 2* (the review of step 1). Load resolves seven settings against the
config file's directory (`resolvePaths`), and step 1's advice to move
bridge.yaml kept dataDir's meaning alone: a config at /srv/music/conf with
`libraryRoots: [..]`, moved to /etc/bridge as advised, would serve /etc.
Round 2's CLI words, wherever they said to move bridge.yaml (init's line,
both doctors' hint), named all seven, in resolvePaths' order, to be set to
an absolute path first where relative, and said what a `BRIDGE_*` variable
that gives one does: Load resolves it the same way, so it is changed where
it is set; round 3 took those steps out of the words (below). Which of them
were relative was not asked: init's kept config, the environment and the
file each say it differently, so the list was the whole fixed one, and
round 2's advice test read resolvePaths' source for the settings the words
had to name (since round 3, the settings the doc must name; since round 4,
`TestTheReadmeNamesEveryPathSettingLoadResolves`). The journal's words are
step 1's: they name no value (B505), and the round kept them as they were.
Nothing held serve's line before its roots' check either: step 1's serve
tests read the journal once `runServe` had returned, and the check's refusal
of a loopback install goes to stderr, outside the journal.
`serveOpts.rootsCheck`, nil in production, stands in for the check where
serve enters it, and `TestServeSaysItsLayoutBeforeItTouchesARoot` reads the
journal there, over roots that answer and over a root that is not there
(`writeLayoutConfigLeaving` makes every root but that one), so a line
logged after the check fails it. Two cases the review asked for passed from
the start and stay as guards: serve run from inside a root with a relative
`--config` warns once, and a kept config with no dataDir names its default
data directory inside a root.

*Round 3: the words name the layout, and the steps moved to one doc* (a
scope cut, after the review of round 2). Each round whose words generated
the steps to move the files met a layout they broke: round 2's, which set
each relative path setting to an absolute path before the move, pinned a
setting that points into the data directory being moved (`tlsCertPath:
./data/server.crt`, `upscale.variantsDir: data/variants`) to its old place,
which breaks every paired device's pin or makes a directory inside the root
again, and a dataDir left out read either way. So round 3's CLI words
generated no step: they said one fixed sentence, the same for every layout,
and sent the operator to a procedure in README.md, which round 4 took out
with the sentence (below). The console's doctor carries the CLI's words,
paths included: its report is a success body, where the console keeps a
path the operator configured (`admin-console.md`'s B604 bullets), B505's
rule takes such a path, and a managed bridge has no line. The claim that
serve says its line before anything touches a root was false, in the rule,
`runServe`'s comment, `serveOpts.rootsCheck`'s and the order test's: Load
validates a non-empty `upscale.variantsDir` or `upscale.tempDir` through
`fsutil.IsUnderAny`, which resolves each root's links, before the line; the
order test proves the order against `CheckLibraryRootsAccessible` alone (its
name kept, which the dated records cite), and that earlier path is left as
it is, a follow-up.

*Round 4: the fact and the hazard, and nothing else* (a scope cut, after the
review of round 3). Every finding on the advice to move the files came from
the remedy: the steps generated in rounds 1 and 2, and round 3's README
procedure, which a written-out `tlsCertPath` or `tlsKeyPath` under a moved
data directory defeated (the next start mints a new pair, which every paired
device refuses), whose "a relative path keeps its meaning" held only where
the relative layout was kept, whose carve-out missed a folder it moves that
is or holds a root, and which missed a custom TLS pair and
`autocert.cacheDir`; and serve's journal still said round 1's per-layout
advice (`journalFix`). B884's job is to make the layout visible, and how to
move an install is the operator's decision, so every surface says the
layout's fact and the hazard, and nothing after it: `Hint` is `layoutRisk`
alone, `Warning` and `JournalLine` the fact, by path and by setting, then
`layoutRisk`; `layoutFix`, `layoutDoc`, `layoutDocSection` and `journalFix`
are gone. Round 1's per-layout journal words never reached main, so nothing
that shipped changes. README.md's procedure went with them: a short note,
"The bridge's files inside a library root", says what the warning means and
lists the settings in bridge.yaml that name paths, how a relative one
resolves and what a `BRIDGE_*` variable does, and no step. One change to the
fact: a file that is the first root holding it is said to be that root,
where round 3 said it was inside it (bridge init --dir /cfg --library
/cfg/data: "the data directory /cfg/data is library root /cfg/data
(libraryRoots[0])"). A data directory that holds a root, the config apart,
is said on no surface: a root inside the data directory is not the data
directory inside a root; the config inside that root is said alone. The
tests find a layout's warning by the hazard, whatever its fact says (an
equality line has no "inside"), and count it before any exact pin.

*The tests.* In internal/config: `TestThePredicateComparesEachOSsFormsByTheirNames`,
`TestTheLayoutResolvesRelativePathsAsLoadDoes`,
`TestTheLayoutsFormsAreThisHostsFilepath`, `TestTheLayoutCheckRunsOnStringsAlone`,
`TestALayoutJoinedOnlyThroughALinkIsMissed`,
`TestTheLayoutsWordsNameWhatLiesInsideWhichRoot`, `TestNoSurfaceSaysWhatToDo`
and `TestTheReadmeNamesEveryPathSettingLoadResolves` (round 2's advice test,
renamed in round 4); in internal/doctor,
`TestRunPrintsTheInstallLayoutLineAfterTheDataDirLine`; in cmd/bridge,
`TestBothDoctorsWarnOfTheBridgesFilesInsideALibraryRoot`,
`TestNoDoctorWarnsOfASiblingThatSharesARootsPrefix`,
`TestADataDirectoryThatIsAFileInsideARootFailsAndWarnsBeside`,
`TestAManagedBridgesDoctorSaysNothingOfItsLayout`,
`TestTheDoctorsReportOfAHealthyLayoutIsAsItWas`,
`TestBridgeInitWarnsOnceOfTheLayoutItWritesOrKeeps`,
`TestBridgeInitWarnsOfAKeptConfigsDefaultDataDirectory`,
`TestBridgeInitSaysNothingOfAHealthyLayout`,
`TestServeSaysOnceAtItsStartThatItsDataDirectoryIsInsideALibraryRoot`,
`TestServeSaysEachLayoutAtItsStart`,
`TestServeWithARelativeConfigInsideARootWarnsOnce`,
`TestServeSaysItsLayoutBeforeItTouchesARoot`,
`TestTheConsolesDoctorSaysTheLayoutOfARootAddedWhileServeRuns` and
`TestEverySurfaceSaysALayoutsFactAndHazardAlone`. The record is in
`ops/engineering-log.md`, 2026-11-13, B884 step 1 and its rounds 2 and 3,
and 2026-11-17, its round 4.

*A data directory that is a root serves nothing* (2026-12-22, backlog B1464).
The bridge's own data directory is never served as library content
(`auth-tls.md`'s B1464 bullet), so a library root that is the data directory
serves nothing, and the layout's fact says so where it names that root: where
the data directory is the first root that holds it (`dataIs`),
`InstallLayout.Summary` adds ", and this root serves nothing" to the fact, by
path and by setting alike, so bridge init, both doctors and serve's journal
say it, the hazard after it as before. It is a fact and says nothing of what
to do (`TestNoSurfaceSaysWhatToDo` holds). The check stays lexical and names
the first root that holds the data directory, so a later root that is the data
directory, behind a first root that holds it, is not named, though it serves
nothing either. README.md's note on the bridge's files inside a library root
says the same. `TestTheLayoutsWordsNameWhatLiesInsideWhichRoot`,
`TestBothDoctorsWarnOfTheBridgesFilesInsideALibraryRoot`,
`TestBridgeInitWarnsOnceOfTheLayoutItWritesOrKeeps`,
`TestServeSaysEachLayoutAtItsStart`,
`TestTheConsolesDoctorSaysTheLayoutOfARootAddedWhileServeRuns` and
`TestEverySurfaceSaysALayoutsFactAndHazardAlone` pin the words. The record is
`ops/engineering-log/2026-12/2026-12-22-b1464--fix-b1464-datadir-not-served.md`.
**A busy manifest before the prompt** (2026-11-15, backlog B898 PR 2). The look
before the prompt read `manifest.json` once (`readManifest`, a raw
`os.ReadFile`), and on Windows a verification renaming that snapshot's
manifest, or another program's handle on it, refuses the open with
ERROR_SHARING_VIOLATION or ERROR_ACCESS_DENIED: the look answered
`ErrNotASnapshot`, which bridge restore said as "is not a recognized snapshot
directory", exit 2, for a moment's hold. The look reads through the typed read
now (`atomicwrite.ReadWithRetryCtx` on the command's context: five attempts,
750 ms of scheduled waits, those two errors alone asked again), its seam
`readSourceManifest`, and decodes what it read itself; `readManifest` is
unchanged. A refusal past the schedule is `ErrSnapshotBusy`, wrapping the
read's error spelled as given (`spelledAsGiven`), which bridge restore says in
words of its own, exit 1: the snapshot as given was busy, its manifest being
written or held by another program, most likely a virus scanner, and to run
it again in a moment. A stop in the waits is told apart before the
not-a-snapshot branch: its context's error, neither refusal, which bridge
restore says with exit 1 and no prompt. A manifest that does not decode is
`ErrNotASnapshot` at its first read, as before; so was any other read error
until B871 (below). A hold
past the schedule still refuses the restore, now in busy words, and a read
that blocks waits as long as the filesystem does. The look's worker runs the
source worker's end hook (`sourceWorkerEnded`), so a test joins it before it
puts its read seam or the typed read's predicate back. What stays open is
follow-up F3.

The record is in `ops/engineering-log.md`, 2026-11-12, B826, and
2026-11-15, B898 PR 2.

**A newer snapshot, a failed read and a late stop** (2026-12-25, backlog B871).
The look took every failed lookup and read for no snapshot, left a newer schema
to the restore's refusal after the prompt, and let the prompt come after a stop
that came while it read. A failed lookup or read now shows no snapshot by a
closed list alone: `fs.ErrNotExist`, `syscall.ENOTDIR`, or a folder that a stat
after the failed read finds in the manifest's place. An error the look found
stands over a stop, since it says more. The record is
`ops/engineering-log/2026-12/2026-12-25-b871--fix-b871-restore-look.md`.

## B1875 — a public console behind a proxy, and the address it listens on (2026-12-29)

- **`bridge init`, serve and both doctors say once, in one set of fixed words, and never refuse, that a public bridge's console is set to answer plain HTTP for a proxy at an address that is neither a loopback IP nor `localhost` (`plainConsoleBeyondLoopback`; the doctors' line is `console-proxy`)** (2026-12-29, backlog B1875). **Don't look a name up, put a value of the config in the words, change an exit code or `serve --validate-config`'s answer over it, or give a doctor line where there is nothing to say, to a managed bridge or to init's preflight.** → History-rules-cli-serve.md

*The question.* With `deployment.adminTLSTerminatedByProxy` on, the console
itself answers plain HTTP and a proxy puts HTTPS in front. `bridge init` gives
it `127.0.0.1:7789`, which a proxy on the same machine reaches. A proxy on
another machine or in a container needs another address, so the config takes
any, and nothing here refuses one (`TestValidatePublicModeAllowsNonLoopbackAdmin`).
`plainConsoleBeyondLoopback` asks the loaded config three things: whether it is
public, whether the proxy setting is on, and whether
`config.ValidateLoopbackAddress` refuses `adminAddress`. That last one is the
rule a loopback install's console is held to: a loopback IP, any of them, or
exactly `localhost`. It looks no name up.

*The words.* They are fixed and hold no value from the config. init and serve
say them whole (`consoleProxyNotice`), and the doctors' line has their first
sentence for its summary and the second for its hint. They say no more than
the settings show. "Is set to" and "may reach": a name can lead back to this
machine, and a doctor reads the settings and not the listener. "If the proxy
can reach 127.0.0.1": one in a container may not. `BRIDGE_ADMIN_ADDRESS` stands
beside `adminAddress` because the environment can set the address in the file's
place.

*Where each says it.* init on stderr, in `finishInit`, which every run that
succeeds passes once, with a file it wrote or one it kept, with the preflight
or without, and with `--no-service` too. Its preflight has no such line
(`initPreflightDeps`), so a run says it once. serve in its journal at Warn, once
at each start, right after the install layout's line, for the config it starts
from, the environment's overrides included. `bridge doctor` and the console's
doctor in a warn line of its own, right after install-layout
(`doctor.Deps.ConsoleProxy`, from `doctorConsoleProxy`), and with no line at all
where there is nothing to say, so that every other report is what it was. A
managed bridge's report leaves it out as it leaves out install-layout, since the
address and the proxy are its host's to set.

*What it doesn't do.* It changes no exit code, and `serve --validate-config`
still succeeds: an update asks that before it installs, and must not be held
back by a notice. No setting silences the line. Whoever chose such an address on
purpose reads it at each start.

*The tests.* `TestInitSaysOnceThatItsConsoleIsForAProxy`,
`TestServeSaysOnceThatItsConsoleIsForAProxy`,
`TestAServeThatRunsSaysOnceThatItsConsoleIsForAProxy`,
`TestBothDoctorsSayOnceThatTheConsoleIsForAProxy`,
`TestTheConsoleProxyLineChangesNoAnswer` and
`TestTheConsoleProxyNoticeIsAPublicBridgesAlone`, and in internal/doctor
`TestRunPrintsTheConsoleProxyLineAfterTheInstallLayoutLine`. The record is
`ops/engineering-log/2026-12/2026-12-29-b1875--fix-b1875-console-address-follows-proxy.md`.

## B664 — a `bridge init` run that keeps the config prepares the data dir serve will use (2026-11-13)

- **A `bridge init` run that keeps the config (`--yes` without `--force`, or a no at "Overwrite?") prepares the data dir serve will use before its preflight and any service work, and installs the unit on it: the config loaded as serve loads it (`loadServeConfigFile`, `BRIDGE_DATA_DIR` and a relative or default `dataDir` included), what serve refuses of a config it has loaded (`serveConfigRefusal`, in serve's own line; since B1832), the record's check (`refuseDataDirAway`), then serve's preparation (`prepareServeDataDir`), the two steps serve takes before its lock; a config that does not load or that serve refuses, a data dir its record refuses and one serve cannot make or use exit 1 with nothing made or installed, a permission error saying to run init as the bridge's user (`prepareKeptDataDir`; it and the menu's install both ask `prepareServiceDataDir`)** (2026-11-13, backlog B664; 2026-12-28, backlog B1832). **Don't make the data dir before serve's refusals of the config and the record's check, take it from the file without the environment or from init's own default, make one for a config that does not load or that serve refuses, ask what serve's preparation does not ask (whether it can be written), let `--skip-doctor` skip it, or install the unit on another directory than the one prepared.** `TestAKeptConfigsDataDirIsMadeBeforeItsServiceIsInstalled`, `TestAKeptConfigWhoseDataDirServeRefusesInstallsNoService`, `TestAKeptConfigWhoseDataDirsRecordRefusesItInstallsNoService`, `TestAKeptConfigThatDoesNotLoadInstallsNoService`, `TestAKeptConfigServeRefusesInstallsNoService`, `TestAKeptConfigWhoseDataDirThisUserCannotMakeInstallsNoService`, `TestAKeptConfigsDataDirThisUserCannotWriteIsTaken`, `TestAKeptConfigWithAGoodDataDirIsKeptAsItIs` and `TestANewConfigsDataDirIsMadeBeforeItsServiceIsInstalled` pin it, through a stand-in for init's host (`initHost`, which the suite's TestMain refuses). → History-rules-cli-serve.md

*The gap.* `bridge init` run again over a config it keeps (`--yes` without
`--force`, or a no at "Overwrite?": the re-run after an upgrade, after the
data directory moved, or the install guide followed twice) said "keeping it",
installed the service on that config and started it, and said it was done,
with no look at the data directory: the keep branch went from the preflight to
`finishInit`. The unit systemd and launchd run has the data directory for its
working directory (`WorkingDirectory` in `internal/packaging`'s templates), so
one that was not there failed the unit at its chdir (systemd's 200/CHDIR,
`Restart=always` then its start limit) before serve, which makes a data
directory that is not there, could run; and the data directory init handed the
unit was `priorInstallFrom`'s, the file's `dataDir` without the environment,
or init's own `<dir>/data` where the file did not read or parse. A data
directory serve refuses (B606's shapes; the record's refusals, B651 and B741)
and a config serve does not load were installed all the same. Red at e1478b23,
main's code and the seam below: 64 subtests (the permission test's three,
written after, run against that commit's code), each run answering 0 with a
unit installed on a working directory that was not there, on the file's
`dataDir` where `BRIDGE_DATA_DIR` named another, over each shape serve
refuses, each refusal of the record, each config that does not load and a data
directory this user cannot make.

*Prepare, as serve would (the brief's choice (a)).* Serve does not refuse a
data directory that is not there: its preparation makes it, and the doctor's
data-dir line calls it ok. Reporting alone, the brief's (b), would have had
init refuse what serve takes, a rule stronger than serve's, or warn and leave
the unit failing at its chdir. So the run makes it with serve's own function
(`prepareServeDataDir`: `fsutil.MkdirAll` at 0700, which run as root gives
each directory it makes its parent's owner, then a directory required there;
never `os.MkdirAll` and a chmod, which init's first install keeps for the data
directory it makes beside a new config), and only once the record's check has
taken the data directory, since one that is not there may be a volume not
mounted yet (B651). These are the two steps serve takes before its lock, and
the two `holdDataDirForMutation` takes for restore, reset-player,
clear-missing and the DAC bind: no third copy of the rules, and nothing
stronger, since whether the data directory can be written is not asked, as
serve's preparation does not ask it (B659).

*Serve's data directory, not init's guess.* The config is loaded as serve
loads it (`loadServeConfigFile`, over `config.LoadFileAt`): the BRIDGE_
variables apply, `BRIDGE_DATA_DIR` among them, and a relative or missing
`dataDir` resolves against the config's directory. The unit is installed on
the data directory the gate prepared. A config that does not load (a misspelt
key, a value Load refuses, text that is not YAML, a file this user cannot
read) is refused in the load's words, and no data directory is made, init's
own `<dir>/data` least of all: serve stops at the same load. In a container
init and serve share an environment; a service manager whose environment lacks
a variable init's shell sets runs serve on the file's `dataDir`, which serve
checks and prepares itself as it starts.

*The exit policy.* Every refusal exits 1 before the preflight and any service
work, the config not changed and no unit installed or started, each saying how
to go on. Definite blockers, which serve refuses for any user: a config that
does not load; since B1832 one that serve loads and refuses (below); the
record's refusals (the volume away, B651; the identity
missing or another's, a marker or a record that does not read, B741); an entry
in the data directory's way (a regular file, a link to one or a link to
nothing, at it or above it, B606). Permission uncertainty, which the doctor
reports as not checked because it may run as anyone: a record or a marker this
user may not read is refused as every command refuses it
(`refuseDataDirAway`), saying to run init as the user the service runs as; a
data directory this user cannot make (a parent it may not write or search) is
refused in the preparation's words, saying to run init as the bridge's user or
to set `dataDir` to a directory that user can make or use; and a data
directory that is there is taken whatever this user may do in it, as serve's
preparation takes it: what can be written there is the lock's fallback and the
player's preflight's to say (B606), and the doctor's (B659). Init installs a
unit that runs as the user who runs it (systemd's and launchd's user units,
Windows' Startup launcher), so what this user cannot read or make, that unit's
serve cannot either; one this user may not search fails that unit at its
chdir, which init does not ask either, being no check serve's preparation
makes (a follow-up).

*Where it sits.* Right after the keep decision, beside the rewrite's own
`refuseDataDirAway`: before the posture warning, before the preflight, which
would grade a certificate in a data directory serve refuses ("absent (init
will mint)" of a volume away, from a run that mints nothing), and before the
launch choice and any service work, so a refusal leaves nothing installed or
started. `--skip-doctor` skips the preflight alone: serve takes no flag past
its own refusals, and a unit installed past one fails at every start. The run
says that it keeps the config first, then the data directory it made, or why
it refuses.

*Windows.* The SCM service and the Startup-folder launcher set no working
directory, so a data directory that was not there never failed the launch
there, and serve made it as it started. The run checks and prepares the same
data directory there, the loaded config's (`%PROGRAMDATA%\1-bit-bridge` holds
the SCM service's log alone), and refuses what serve refuses: a junction to a
directory is taken, and one whose target is gone stands in the way, by
fsutil's walk (`TestNotADirectoryTakesAJunctionToADirectory`, Windows only).
The round's tests ran on Linux (legion0); macOS's and Windows' runs are CI's,
and here `go vet` for both, which shows they build and nothing of their
runtime.

*B727's reads.* B727 listed init keeping the config among the reads that ask
the record nothing, since it wrote nothing in the data directory. It makes the
data directory now, so it asks first:
`TestEveryCommandThatWritesTheDataDirRefusesItWhileItsVolumeIsAway` holds it,
its row moved there from
`TestTheDiagnosticsStayAvailableWhileTheDataDirsVolumeIsAway`, and B727's line
lists it with the commands that ask.

*The seam.* `finishInit`'s host calls (the installs, the detached start and
the browser) go through `initHost`, which a test replaces to see the unit init
would install and whether its working directory was a directory then, as
systemd and launchd change into it when the unit starts; the suite's TestMain
puts one that refuses, and fails the suite on any ask, so no test reaches the
host's service manager.

*What serve refuses of the config (2026-12-28, backlog B1832).* On Linux the
install now restarts a bridge that runs, as on macOS it always stopped one
first (config-lifecycle.md). So a run that kept a config serve loads and then
refuses would have stopped a bridge that works for one that does not start. The
run asks `serveConfigRefusal` right after the load: two library roots with one
folder name, or a TLS path variable naming another path than serve's. The
refusal is serve's own line, with init's closing words after it, and it comes
before the record's check, so nothing is made. Every run
that keeps the config asks, `--no-service` and Windows among them, as every one
stops at a config that does not load. The variables are those of init's own
environment, which the service does not get: a serve in that shell would refuse
them. The menu's install asks the same function, `prepareServiceDataDir`, and
prints serve's line alone, then its own.

*Not taken.* Reporting alone, for the reason above. Making the data directory
before the record's check: a volume not mounted. A probe of whether it can be
written: B659. The roots' reach (`CheckLibraryRootsAccessible`) and a root
inside another through a link (`manifest.CheckNestedRootLinks`), which serve
refuses at its start too, before its data directory: both look at the folders on
the disk, and a run with `--no-service` may keep a config whose folder is away.
They are asked with B1832, for the install alone: by init right before it
(`serviceStartRefusal`), and by the menu here (`askRoots`). `serveConfigRefusal`,
which this PR left as a follow-up beside them, came with B1832 too.

Pinned by the tests the line names; six negative controls, each predicted by
name, turned their rows red (the gate's call removed, the record's check
dropped, serve's preparation replaced by `os.MkdirAll`, the prepared data
directory not handed to the unit, the gate moved after the preflight,
`--skip-doctor` skipping it). The record is in `ops/engineering-log.md`,
2026-11-13, B664.

## B1869 and B1870 — the launcher menu keeps an installed update, and installs its service on serve's data dir (2026-12-27)

- **The launcher menu's "Start the bridge now" ends the menu, before its serve or after it, once an install has replaced the program the menu runs, and off Windows the menu's "Install as a background service" installs nothing where `prepareServiceDataDir` refuses (a config serve does not load or refuses, a library root serve refuses, a data dir serve would not use), and gives the unit the data dir serve uses** (2026-12-27, backlog B1869, B1870; one function since 2026-12-28, B1832). **`actStartNow` must ask `menuReplaced` (its last serve's updater, then the install marker) before it serves and again once serve has returned, and never serve over a yes: that start would put the old program back.** A yes before a serve prints two lines and returns 0. A yes after one prints the same lines and returns serve's own code, a stop's 0 as a restart's 75. Either ends the menu, and every other case, an exit 75 with no install included, goes back to it. **A menu started after the install must serve, since serve's housekeeping is what puts a program back after an install that really failed: never take a marker armed before this process started (`menuStarted`) for a yes.** **Never end the menu by the exit code alone, or keep an answer from before serve returned for the one after it.** **`menuReplaced` must first wait for an install or rollback of the menu's own still under way (`Updater.WaitSwap`): ending this process between its renames can leave no program in its place, and a serve over it puts the old program back.** **The question must only read: never take the marker's lock, make a file, or read the marker of a data dir that is away (`dataDirAway`).** **Off Windows the install must ask `prepareServiceDataDir` before it makes the log's folder, and give the unit the data dir that answers, never a guessed `<config folder>/data`.** It asks after the root question and the Administrator refusal. The unit does not carry `BRIDGE_DATA_DIR` on: where the service manager lacks it, serve runs on the file's `dataDir`.
  `TestAMenuStartEndsTheMenuOnceItsServeInstalledAnUpdate`,
  `TestTheMenuStartsNoSecondServeOverAnInstalledUpdate`,
  `TestTheMenuServesNothingOverAnUpdateInstalledElsewhere`,
  `TestAMenuStartEndsTheMenuOverAnUpdateInstalledElsewhere`,
  `TestAMenuStartServesWhereNoInstallSinceItsStartReplacedIt`,
  `TestAMenuStartWaitsForItsOwnInstall`,
  `TestAMenuStartReturnsToTheMenuWithNoUpdateInstalled`,
  `TestAMenuStartWhoseServeBuildsNoUpdaterReturnsToTheMenu`,
  `TestTheMenuInstallsItsServiceOnTheDataDirServeUses`,
  `TestTheMenuInstallsNoServiceServeWouldRefuse`,
  `TestTheMenuPreparesNothingBeforeItsOwnRefusals`,
  `TestTheMenuInstallsOnWindowsAsBefore` and internal/updater's
  `TestSwapPendingFromAnInstallUntilItsRollbackLands` pin it.

*What was true of an update (B1869).* With no service installed, "Start the
bridge now" runs serve in the menu's own process and comes back to the menu
once serve has returned. An update installed from that bridge's console swaps
the program at its path and asks for a restart; with no service manager to
make one, the console says to start the bridge by hand, and the menu is where
an owner does that. But the menu's process was still the old version. Its next
serve found the install's marker, was not the version the marker names, took
an install less than six hours old (`updater.RecencyWindow`) for one that had
failed, and put the old program back. The owner lost the update by doing what
the console said.

The same happened to an owner who left `bridge` open at its menu, or serving
from it, and ran `bridge update` in a second terminal. With no service
installed that command names the console's Restart as one way to go on. The
menu's next start then undid the update.

*What the menu asks.* One question, `menuReplaced`: has an install replaced
the program this menu runs? `actStartNow` asks it before it serves, where a
yes ends the menu with 0 and nothing serves. It asks again once serve has
returned, where a yes returns serve's own code and ends the menu: 75 after the
console's restart, 0 after Ctrl-C, since the program at the path is a new one
either way. The first answer is never kept for the second: an install can
finish while serve runs or drains. Everything else goes back to the menu as
before: a stop, a restart asked for by the Settings page, an update rolled
back while that serve ran, and a start serve refused before it built an
updater.

*The menu's own updater.* The updater knew its own swap already:
`swapPending`, set once an install's swap has landed and cleared by a rollback
alone, once its put-back has. `Updater.SwapPending` reads it and changes
nothing. `actStartNow` takes serve's updater as serve builds it, before
anything serves, and keeps it in `menuUpdater`: serve's drain is bounded, so a
swap can land once serve has returned and the menu is back. A start that
builds no updater leaves the one before it in place.

*A swap still under way.* The question waits first for an install or a rollback
of that updater's which has taken the marker's lock and not ended
(`Updater.WaitSwap`; `swapMu`, which `Install` and `Rollback` hold from there
to their end). Until then neither answer is right: ending the process between
Windows' two renames leaves no program at its path, and it is this process
that puts the old one back where the new one is refused its place; and a serve
started over that marker waits for the marker's lock and then takes the landed
install for a failed one. After the wait `SwapPending` and the marker say what
became of it, a second, newer install included, which starts with
`SwapPending` already set. A download is not waited for, nor one that holds the
marker's lock and not yet `swapMu`: each asks its context again once it has
both, so it writes nothing after a serve that has stopped. A marker that
updater armed itself is no yes after the wait: its swap did not land, and the
old program is back, whatever became of the marker. The tries of an install
that is refused its place take some 25 s at the longest, on Windows, the stop
of the service included; the disk's own time comes on top, and has no limit.

*The install marker.* An install another process made shows in its marker
alone, `update-state.json` in the data dir. The marker is a yes only where two
things hold. A start of this program would take that install for a failed one:
`updater.DecideBootAction`, which serve's own housekeeping asks, answers
`BootInstallFailed`. And the install was armed since this process started: its
`AttemptedAt` is later than `menuStarted`, both by the wall clock. The second
condition keeps the way out open. After an install that really failed, serve's
housekeeping puts the program back, so a menu started after that install has
to serve. Without the condition every start would end such a menu, for six
hours.

*Where it looks.* In the data dir serve would use: the config loaded as serve
loads it (`loadServeConfigFile`), then the record's check (`dataDirAway`),
since a folder left where a volume is not mounted, or another bridge's, can
hold a marker that is not this bridge's. A config that does not load, a data
dir that is away, no marker, or one that cannot be read is a no, and what is
wrong is then serve's to say, in its own words. The question only reads: it
makes no file, and it does not take the marker's lock (`updater.LockState`),
which would make the lock's file.

*Accepted.* Another process's swap still under way is not waited for. One
whose marker says its swap has begun ends the menu, which that process does not
need; one that begins after the question can still land before the serve's
housekeeping, which then puts the old program back, as with any start. An
install of the menu's own that arms between the question and the serve's start
is not waited for either. An install armed before this menu started and swapped after
it is not seen, nor one that a clock set back in between dates before the
menu. Where the marker alone says so: past six hours, or once another start
has confirmed the install, a start puts nothing back, so the menu serves with
its old program as it did. A rollback that failed and left no program at its
path keeps the swap pending, so the menu ends there too; the console has said
by then how to put the file back.
Each question loads the config again, so a warning that its load logs is
logged again.

*The setup's own start.* On Windows the setup that the menu runs can start the
bridge in the menu's process too (`finishInit`, "Start the bridge now in this
terminal?"). That start is as it was. It asks nothing, before or after, and it
hands the menu no updater, so the menu goes on after an update installed
there. The next "Start the bridge now" sees that install by its marker. The
setup run again, and the bridge started from it, would not see it and would
put the old program back.

*What was true of the service (B1870).* "Install as a background service" gave
the unit `<config folder>/data` for its working directory and never read the
config: the folder `bridge init` gives a first install, and another one than
serve's once `dataDir` names a folder of its own. systemd and launchd change
into it before they start the bridge, so where it was not there the menu said
"service installed" and the bridge never listened. `bridge init` had the same
gap over a config it keeps until B664. Nor did the bridge listen where serve
refuses the config at every start, as it does over two library roots with one
folder name.

*What the install asks.* One function, with no rule of the menu's own:
`prepareServiceDataDir`, which that run of init asks too. It loads the config
as serve loads it. `serveConfigRefusal` comes first: two library roots with one
folder name, or a TLS path variable naming another path than serve's. It
refuses in serve's words, and the menu adds none of init's. The record's check
and serve's preparation come next, and refuse in init's words, as does a config
that does not load, one naming an unknown Tailscale mode included. After any of
them the menu says "service not installed." and goes on. Until B1832 the menu
asked `serveConfigRefusal` itself and read the config twice, a moment apart.

*What a refusal leaves.* The question comes after the root question and the
Administrator refusal, so an owner who backs out there has had nothing
prepared, and before the folder of the service's log is made. In each refusal
the tests lay out, nothing is installed and the disk is afterwards as it was,
with no data dir and no log folder made. That is not so of every refusal:
where a folder above the data dir could be made and the data dir could not,
that folder stays.

*The environment is the menu's.* The data dir is the one serve uses with it,
and a TLS path variable is judged in it, where a serve in that shell would
refuse it too. A service does not inherit that shell, so what the variables
decide is only as good as the menu's own environment. The unit does not carry
`BRIDGE_DATA_DIR` on: under a service manager without it serve runs on the
file's `dataDir`, which it checks and prepares itself as it starts.

*Windows* is asked nothing and keeps `<config folder>/data` in the
parameters: neither the SCM service nor the Startup launcher reads a working
directory. A service is installed there over a config serve refuses, as
before. The menu's own state decides (`menuState.isWindows`), never
`runtime.GOOS`, so a test on Linux runs both sides.

*The seams.* `menuStateNow` is `detectState`: a test hands `menuLoop` a state
of its own, where the real lookup could find a service of the host. The
install goes through `initHost`, which the suite's TestMain replaces with one
that refuses, so no test reaches the host's service manager.
`Updater.SetSwapPendingForTest` stands in for an install's swap, which no test
outside internal/updater can make. `menuStarted` is a variable, so that a test
can date the menu before a marker or after it.

*Not taken.* Ending the menu on exit 75: a restart asked for by the Settings
page installs nothing, and a stop after an install is 0. A marker, a flag or
an exit code of the menu's own: its updater and the install's marker have the
answer. The marker without the menu's start, for the reason above. Waiting
behind the marker's lock for an install under way. Running the new version in
the menu's place: a change of its own. The roots' reach
(`CheckLibraryRootsAccessible`) and a root inside another through a link
(`manifest.CheckNestedRootLinks`), which serve refuses at its start too: both
look at the roots on the disk, and `prepareServiceDataDir` asks neither. Asking
`serveConfigRefusal` in `bridge init` too, which B664 names as a follow-up, came
with B1832.

Pinned by the tests the line names. Twenty-one controls, each with its red
cases predicted by name before it ran, turned those cases red: the updater's
answer always no; the menu ended on 75 alone, and on every 75; no question
before a serve; the answer taken as the updater is handed over; the log's
folder made first; the guessed folder in the unit; `prepareKeptDataDir`'s
refusal ignored; the config and the data dir asked for on Windows too, and
before the root question; a rollback that leaves the swap pending, one that
clears it before its put-back, and one that answers another error where it
leaves no program; the marker's half always no, asked after serve alone, and
asked before it alone; no comparison with the menu's start; `dataDirAway` not
asked; the marker's lock taken for the question; and `serveConfigRefusal` not
asked, and asked once the data dir is made. Each ran over every test of the
menu's start and install, or over all of internal/updater, and turned nothing
else red there, but for one case of an older backup test in one run, a race of
that test's own. The record says how that was settled:
`ops/engineering-log/2026-12/2026-12-27-b1869--fix-b1869-menu-update.md`.

## B1948 — the menu's wipe never takes a music library kept in the settings folder (2026-12-28)

- **The menu offers the wipe of the settings folder, and carries it out, only where every library folder the settings name lies outside that folder (`libraryKeepsSettings`, asked just before the offer and again once WIPE was read, each time of the settings file as it is then): the folders in effect and the ones the file names itself (`libraryLayoutIn`), each compared by `integrity.LibraryLayout.Overlap`; one that is the settings folder, lies in it, holds it or cannot be compared withholds the wipe, and so do settings that cannot be read or that hold a library folder with no name or no value (`namelessRoot`); settings that changed while the folders were compared are asked about anew** (2026-12-28, backlog B1948). **Don't ask of one of the two lists alone, trust a decoded list to hold every entry of the file, drop the read behind the comparison, compare the paths by their text, keep the first answer for the second, quote the file or its read's error in the reason, hand `os.RemoveAll` the folder a link leads to, or let the prompt say more than was checked.** The wipe's other rule, that no service may be there, is in `config-lifecycle.md` (the entry on `Uninstall`); its check stays the last one before the deletion.
  `TestTheWipeIsWithheldWhereTheLibraryCanBeInTheSettingsFolder`,
  `TestTheWipeIsWithheldWhereTheSettingsDoNotSayWhereTheLibraryIs`,
  `TestALibraryNamedBetweenTheOfferAndWIPEIsKept`,
  `TestALibraryNamedDuringTheComparisonIsKept` and
  `TestTheWipeIsCarriedOutWhereTheLibraryLiesOutside` pin it.

*What was true.* The menu's uninstall row offered to delete the settings
folder and said that the music library is not touched, since library folders
lie outside it. Nothing holds an owner to that. `bridge init` and `bridge
library add` take a folder in the settings folder for the library, and a link
that leads into it, and say nothing of where it lies. `WIPE` then deleted the
recordings with the settings, by `os.RemoveAll`, so no trash had them.

*Which folders it asks about.* Each call reads the settings file once and
takes two lists from the same bytes: the folders in effect
(`config.LibraryRootsOf`), and those the file names itself
(`libraryLayoutIn`, which `--gc` and the orphan sweep ask for the same
reason). `BRIDGE_LIBRARY_ROOTS` replaces the file's list. With it set, a
folder that only the file names is not in effect and still holds the owner's
music, and one that only the variable names is in no file. Nothing is
validated, so settings that name no library folder read as such, and the wipe
goes on.

*The comparison* is the one before the bridge's other deletions (B1658),
`integrity.LibraryLayout.Overlap`, with the settings folder for its tree. It
resolves links on both sides, compares folders by identity where two
spellings can name one, and answers with a reason where a path does not
resolve. So a library folder outside that is a link into the settings folder
counts, and a link in the settings folder that leads out does not: the wipe
takes that link and leaves the music. It is asked of one library folder at a
time, because the menu's reason names the folder, and only whether it answers
counts, because its own words speak of the variants directory. `DataDir` stays
empty. The one exception it knows, a data directory that a root's scan passes
over, is about what a sweep takes for an orphan, and says nothing about the
deletion of a whole folder.

*What withholds the wipe.* A library folder that is the settings folder, lies
in it or holds it, one that is missing below it among them, and one that
cannot be compared. The menu gives one reason for all of these, and it is true
of each: the two overlap, or the bridge cannot tell whether they do. A library
folder that is missing and lies elsewhere withholds nothing. Its disk is away,
and the wipe does not reach it.

*Settings that do not say where the library is* withhold it too: a file that
is gone or empty, one that is no YAML or holds a key this build does not know,
and a library folder with no name, which `Overlap` passes over. An entry with
no value counts too (`- `, `- null`): yaml.v3 leaves it out of a list of
strings and says nothing, so the decoded settings are those of a file that
never had it, and only a list of pointers shows it (`namelessRoot`). The reason
names the file and says what to do. It quotes neither the file nor the error,
since yaml.v3 puts the text it refuses into its errors.

*When it asks.* Once the service is gone and "service uninstalled." is said,
just before the offer, so that nothing is offered which would then be
refused. And again once WIPE was read, of the file as it is then: the question
can stand open while the console or another terminal changes the settings. A
comparison can last as well, over a disk that is slow to answer, so each time
the file is read once more behind it, and where it changed, the new settings
are asked about in the same way. The look for a service comes after all of
that, so it stays the last thing before the deletion, as B1831 left it.

*What the prompt says.* What was checked and no more: the wipe removes the
settings folder named above it, and the library folders in the settings lie
outside that folder.

*What stays as it was.* The two questions and the word to type. The removal of
the service, which a refusal does not undo. And what `os.RemoveAll` is given,
the settings folder by its own name: of a settings folder that is a link it
takes the link, and the folder it leads to stays with all it holds.

*Accepted.* A settings folder that is a link, with the library in the folder it
leads to, is refused, although the wipe would take the link alone. A library
folder on a network disk that does not answer holds the check up, and the menu
with it, for as long as that disk does; nothing is deleted meanwhile. Not seen
are a folder that is in the settings folder and in the library through a bind
mount, which neither a path nor an identity shows, settings that change
between the last read of them and the deletion, and a library that only the
removed service's own environment named: the menu sees its own
`BRIDGE_LIBRARY_ROOTS`, not a unit's.

*Not taken.* A warning in `bridge init` and `bridge library add` about such a
folder: a change of its own, and no help to an owner who has one already. A
search of the settings folder for music that no setting names.

Pinned by the tests the line names. Ten controls, each with its red cases
predicted by name before it ran, turned those cases red and no other test of
the menu, its questions or its uninstall row: no check before the offer; none
after WIPE; the folders in effect left out; the file's own left out; the paths
compared by their text; a folder with no name passed over; settings that
cannot be read taken for none; the decoder's error printed; the folder a link
leads to removed; and "service uninstalled." said after the check. Four more
did the same for the entries with no value and the read behind the comparison.
The record is in `ops/engineering-log/2026-12/2026-12-28-b1948--fix-b1948-wipe-keeps-music.md`.

## B650 — the doctor's bound on a library root (2026-11-13)

- **`bridge doctor` and the console's doctor wait on no library root without a bound: every step of a run that touches a root or anything below it is a work of the runner's `doctor.RootProbes`, on a goroutine of its own, waited for five seconds from when it began (each root's stat and listing; the watch-budget counts; the config's load, which validates the bytes it is keyed by (B1172) and resolves every root where `upscale.variantsDir` or `upscale.tempDir` is set, beside a probe of each root the file names, `config.LibraryRootsOf`; and B796's check of the roots' layout, `ProbeRun.Topology`, its own kind in the roots' class, keyed by the roots in effect, asked of two roots or more and of each run's own `ProbeRun` through `Deps.RootTopology`); a root that does not answer is a fail naming it as configured, a load that does not finish fails config-file, a count that does not finish is never a low one, a layout check with no answer warns why (`Wait.Unanswered`: the limit, a stop or the bound), and the run goes on to every other check; the console's runner keeps its works across its runs (`adminDoctorRunnerWith`), one for a key until its worker returns, at most sixteen on the roots and four loads, and the CLI's commands share one for their process (`cliRootProbes`); a confirmed layout conflict alone names paths, the configured roots and the one spelling its edit derives, to a reader with a shell (install-layout names configured paths alone), and none to a managed deployment's, whose fail names its operator** (2026-11-13, backlog B650; B796, 2026-12-04). **Don't touch a root on a run's goroutine, keep the works anywhere but the runner, begin a second work for a key while one is out, say a root is stuck where the run's caller stopped the run, or name a path below a root but a confirmed layout conflict's to a reader with a shell, never a child a probe found or a filesystem error's words.** → History-rules-cli-serve.md

*The hazard.* A library root on a network mount whose server has gone (NFS,
SMB), or on a disk that spun down badly, holds a stat of it in the kernel for
as long as the mount waits: without end on a hard NFS mount, and nothing
cancels the call. `bridge doctor` is what an operator runs, and the console's
doctor page what an operator opens, to find out why the library is stuck, and
both touched every root on the run's own goroutine: `checkLibraryRoots`
stat'ed and listed each one and ignored its context; Linux's watch-budget
count (`countDirs`) and kqueue's (`manifest.CountWatchSet`) walked every root,
ignoring theirs; and, before any check ran, `buildDoctorDepsWith`'s
`config.Load` resolved every root where `upscale.variantsDir` or
`upscale.tempDir` is set (`validateVariantsDir`, `validateRenderTempDir`,
`fsutil.IsUnderAny`). `doctor.Run` finishes every check before anything is
printed, so `bridge doctor` printed nothing at all, and the console's GET
/api/doctor never answered: the admin server sets no write timeout, the
request's goroutine stayed in the stat after the browser went away,
`/api/doctor` is not serialised, and the Settings page fetches it at every
render (its prerequisite chips), so every render left another goroutine on the
same stat. On a player box (the MPD gate open) the player checklist's outputs
body proves each root's path rule (`mpd.ProveRoots`: a stat of the root, and
of the entries of MPD's music directory), on the goroutine of the call that
began the build, and held the run the same way (`output.md`'s line).

*The works.* `internal/doctor/rootprobes.go`. A runner keeps a `RootProbes`,
whose works are out under a key: a root's probe (`probeRoot`: the stat, then
the listing of a directory, through its `stat` and `readDir` fields, which a
test stands in for), a root's count to a cap (`beginCount`: this platform's
`countRootWatches`, `countDirs` or `manifest.CountWatchSet` over that root
alone), and a caller's work (`Bounded`: cmd/bridge's load of the config). One
work a key at a time: a run that finds one out joins it rather than beginning
another, and the work is held from when it begins until its worker returns,
whatever the run that began it did meanwhile. Its worker keeps what it found
and closes its done channel, so an answer that comes after every run stopped
waiting blocks nothing, and it lets go of its key at once, so the next run
begins afresh: a mount that answers again reads healthy at the next run. A
panic the worker recovers is raised again on the goroutine of the run that
waits for it, where it was raised before the work had a goroutine of its own
(net/http recovers the console's; the CLI's ends the process). A run
(`ProbeRun`, carried as `Deps.RootProbes`) keeps every work it has met, so each
root is probed once a run, wherever the run first asks for it, as before
B650.

*The bound.* A run waits for a work until it answers, the bound from when the
work began passes, or the run's context ends: five seconds
(`rootProbeBound`), as `doctorBackupsBound` waits for the backups folder. A
mount that answers at all answers a stat and a listing of one folder in far
less (a local disk in microseconds, NFS or SMB over a LAN in milliseconds),
and the run is an interactive diagnostic the console runs on every Settings
render. A disk spinning up can take longer, which the line says: run the
doctor again, and the next run finds that work answered and asks afresh.
Counted from when the work began, the bound costs a later run nothing for a
work already past it: that run says at once that the root still has not
answered. `Run` begins every root's probe and every count a check will wait
for at its start (`BeginRoots`, `beginWatchCounts`), and cmd/bridge begins
the probes beside the config's load, so roots that do not answer cost a run
one bound, not one each, and a stalled load and its root's probe one between
them.

*library-roots' words.* A root whose probe has not answered by its bound is a
problem of the fail, named as configured and nothing below it: "library root
<root> did not answer within 5s: its mount may be stalled", or, of a probe an
earlier run began, "library root <root> still has not answered, <d> after the
doctor first asked it: its mount may be stalled", followed once by what to do:
check the server or the disk such a root is on, and its mount, before
removing anything (B651: a volume not mounted yet reads as missing or empty,
and the scan keeps the tracks it indexed there); until it answers the scan
reads nothing under it, and a bridge serve started meanwhile waits for it (its
start stats each root, `CheckLibraryRootsAccessible`); a disk spinning up can
take this long, so run the doctor again; and, on Linux alone, that
`cat /proc/mounts` lists the mounts without waiting on any of them (the
kernel's table, read without asking any filesystem: the one command certain
enough to name). The summary counts every problem ("N problem(s)"), and the
line fails: a root that does not answer is at least what a missing one is,
which fails, and `bridge doctor` exits 1, as for any fail; `bridge init`'s
preflight refuses its run, as for a missing root (`--skip-doctor` passes it).
A root the run did not wait for, its context ended within the bound (the
console's request gone) or the runner's limit holding its probe back, is not
checked, a warn ("N root(s) not checked"), never one that does not answer.
Over roots that all answer, the line is what it was, word for word.

*The watch-budget lines.* Each root's count is a work, to the cap the check
asks (the inotify threshold plus one, or the kqueue budget plus one, in the
work's key), and the counts are folded in the roots' order as the one walk
counted them (`tallyWatches`): the first root's failure, the total reaching
the cap, the sum, so the verdict is the one walk's whenever every count
answers. A count that does not answer is never read as a low one: the line is
a warn, "not checked: the folders under library root <root> were not all
counted within 5s: a mount under it may be stalled, so whether the watcher
fits its share of limit N is not known" (kqueue: the folders and entries, the
budget and its share), with what to do; a failure after it is passed over,
since no verdict is known there anyway; and a total that reaches the cap
without it is still a verdict, the over-budget warning, with the count that
did not finish added. A count is the walk the watcher itself makes, so a root
whose own probe answers can still meet a folder below it on a mount that does
not, which this line alone shows.

*The config's load.* `loadDoctorConfig` reads the file once, before any work
(`config.ReadConfigBytes`, Load's own read: a failure names the path, keeps
its cause and says what to do of a link to no file, and is answered at once,
no work begun; an empty file still reaches the decoder), and runs
`config.LoadBytes` over those bytes as a `Bounded`
work keyed by the path and a digest of what the load reads (the file's bytes
and every BRIDGE_ variable, `doctorConfigKey`), so a load out over the file as
it was, one a root that does not answer holds, is never taken for the file as
it is now: once the console's operator removes that root, the next run loads
the edited file. The work validates the bytes it is keyed by (backlog B1172):
until then it loaded the path again, so a file rewritten between the read and
the worker's start was validated under the first revision's key, and a later
run over that revision, the file restored, joined that work and failed
config-file as a load that had not finished, with no topology checked.
Before the load it reads the roots the file names without
touching them (`config.LibraryRootsOf`: the file through `DecodeFile`,
BRIDGE_LIBRARY_ROOTS, each entry resolved as `resolvePaths` resolves it) and
begins their probes. A load that gives the run no answer is a
`*doctor.UnfinishedLoadError`, and config-file fails in words of its own,
never as a file that does not load: "<path>: its load did not finish within
5s", or "its load still has not finished, <d> after the doctor began it", its
hint saying that root validation holds it: that loading it checks those two
settings against each library root, which a root whose mount does not answer
holds (library-roots names it, from those roots), and that bridge serve, and
every command that loads the config, waits for it too. The work reads no file,
so the hint names no read of one (B650FU named one, until B1172).
The lines that grade what the config sets
say they were not checked, "the config that sets <what> did not finish
loading" (`NotGradedReason`: the ports, tls-cert, data-dir). A load the run
stopped waiting for, or one the loads' limit held back, is not checked, a
warn. A config that sets neither directory loads without touching a root, so
a root that does not answer leaves every other line graded.

*The runner's works.* The console's runner makes one `RootProbes` with the
runner and keeps it across its runs (`adminDoctorRunnerWith`), whose Deps it
rebuilds every time; its requests run unserialised, and each run is stopped
by its request's context. The CLI's commands share one for their process
(`cliRootProbes`): `bridge doctor`, whose `--fix` runs twice, and the
launcher's doctor row and its Setup's preflight (`initPreflightDeps`), which
run in the launcher's process as often as the operator asks. A work that does
not answer holds its goroutine, and the thread under it, until the kernel
lets go, the process's end included, and the console reloads its config at
every run, so a dead root replaced by another, then by another, would each
leave one behind: a runner keeps at most sixteen works on the roots and four
of its callers' (the config's loads) out at once. Past a limit a run begins
no more of that kind and says so: "library root <root> was not checked: 16
earlier probes of the library roots have not answered yet, and the doctor
begins no more until one does", and of a load, "4 earlier loads of the config
have not finished yet, and the doctor begins no more until one does". A root
removed and added again finds its work still out. The loads have a limit of
their own so that roots that do not answer never hold back a load, which with
no directory setting touches no root, nor the report that names them with
it. `bridge doctor` keeps the player checklist's read of the outputs body
the same way since round 2 (`output.md`'s line): a read the process keeps for
each config (`cliOutputsReads`), which every gather over that config waits
on, so a root that holds it holds one goroutine however often the
launcher's doctor row runs; and since round 3 its builders' MPD inspections
(`output.md`'s next line): one in flight for what it reads
(`cliMPDInspections`, `api.MPDInspections`), which every gather's probe,
the gate's or a build's, waits on rather than begin another. No use of the
launcher's doctor row begins a runner or a config's load of its own: the
runner is the process's (`cliRootProbes`), each use beginning a run of it,
and the load a work of it keyed by the file's path, its bytes and the
`BRIDGE_` variables (`doctorConfigKey`), which a later use joins while it
is out; what each use still reads with no bound is the config file itself,
its stat and its read, backlog B884's.

*What it does not do.* No work is cancelled, nothing is unmounted, and no
probe runs in another process: a stat the kernel holds is let go by the
kernel, or by the process's end. The roots appear as configured in the
doctor's report and the console's doctor page, and never in GET /v1/health.
Three other waits on a root are outside the doctor and stay as they were, a
follow-up's: bridge init's own load of an existing install's config
(`withExistingInstallDeps`) and its save, the console's settings saves, whose
validation resolves every root where either directory is set, and GET
/v1/outputs, whose build a root that does not answer holds (the checklist's
read of it is bounded). Nor does it bound the doctor's own files: the
config file and the data directory on a dead mount are backlog B884's. A
data directory under a library root is one: `buildDoctorDepsRun` stats its
database on the run's goroutine before `doctor.Run` (`os.Stat(dbPath)`),
the data-dir line and the player's, the store's and the sidecars' probes
read it unbounded, and the player checklist stats the database inside its
bounded read (`doctorOutputChecklist`) and reads the token file on the
run's goroutine (`tokenFile`).

*The tests.* `TestARunNamesARootThatDoesNotAnswerWithinItsBound`,
`TestTheSecondOfTwoRootsDoesNotAnswer`,
`TestRootsThatDoNotAnswerCostOneBoundTogether`,
`TestARootWhoseListingDoesNotAnswerIsNamed`,
`TestALaterRunFindsTheRootStillNotAnsweringAndAsksItNoMore`,
`TestOverlappingRunsShareOneProbeOfARoot`,
`TestARunStoppedByItsCallerSaysSoAndNotThatTheRootIsStuck`,
`TestALateAnswerIsKeptAndTheNextRunAsksAfresh`,
`TestConcurrentHealthyRunsAllAnswer`,
`TestTheRunnersLimitHoldsNewProbesBackAcrossConfigChurn`,
`TestHealthyRootsReadAsTheyAlwaysDid`,
`TestTheCountsAreFoldedAsOneWalkCountedThem`,
`TestALoadThatDidNotFinishFailsTheConfigLine`,
`TestTheLoadsHaveALimitOfTheirOwn`, and on Linux
`TestACountBelowARootThatAnswersIsNotReadAsALowOne` and
`TestAHealthyLibrarysWatchLineIsAsItWas`, on macOS
`TestACountBelowARootThatAnswersIsNotReadAsASmallOne`, in internal/doctor;
`TestBridgeDoctorNamesARootThatDoesNotAnswerAndGoesOn`,
`TestBridgeDoctorBoundsTheLoadOfAConfigThatSetsItsSidecarDirectories`,
`TestBridgeDoctorLoadsAConfigThatSetsNeitherDirectoryWithoutTheRoots`,
`TestTheDoctorProbesTheRootsBesideItsLoadOfTheConfig`,
`TestTheConsolesDoctorAsksARootThatDoesNotAnswerOnce`,
`TestOverlappingConsoleDoctorRunsShareOneProbeAndOneLoad`,
`TestACancelledConsoleDoctorRunSaysItWasStopped`,
`TestTheConsolesDoctorReadsARecoveredRootAsHealthy`,
`TestTheConsolesDoctorHoldsItsProbesToALimitAcrossConfigChurn`,
`TestTheChecklistSaysABoxThatDoesNotAnswerWasNotRead`,
`TestDoctorRunsInOneProcessShareOneReadOfTheBox`,
`TestADoctorRunTakesOnlyTheReadOfItsOwnConfig`,
`TestAWaitOnASharedReadEndsAloneWithItsContext`,
`TestDoctorRunsInOneProcessShareOneMPDInspection` and
`TestBridgeDoctorPrintsHealthyRootsAsBefore` in cmd/bridge;
`TestBuildersSharingATableBeginOneInspection`,
`TestAProbeWaitingOnASharedInspectionStopsWithItsOwnContext`,
`TestAnEditedConfigurationBeginsAnInspectionOfItsOwn`,
`TestASharedInspectionThatPanicsLetsItsKeyGo` and
`TestTheBuildsProbeSharesTheTableToo` in internal/api; and
`TestLibraryRootsOfIsTheRootsLoadGives` in internal/config. No filesystem a
test can make stops answering, so each stands a root that does not answer in
where the step touches it: the probe's `stat` and `readDir`
(`doctor.NewRootProbesForTest`), the count (`RootProbes.countWatches`),
`Validate`'s containment check (`config.SetRootContainmentForTest`), the
checklist's build (`boxStall`: its read of the indexed tracks held), whose
reads it counts, and MPD's inspection (`mpdConfHeld`, `heldInspection`),
whose inspections begun they count. A run's time is its runner's
(`RootProbes.now` and `timer`: `time.Now` and `time.NewTimer`'s in
production), and since round 2 the four cases that held a run to how long
it took read its waits on a test clock that moves only when the case moves
it (`clockOf`): the wait a run sets, the instant its bound passes, and a
wait it should not set, none of which a loaded host's scheduling moves.
Since round 3 cmd/bridge's stopped console run is stopped once it waits on
the root that does not answer (`RootProbes.SetOnRootWaitForTest`) and the
other root's probe has made its stat and its listing (`rootStall.probed`),
under its 90 s deadline, below its root's ten-minute bound; a case that
gives a wait on the checklist's read up does so through the wait's timer
(`outputsReads.timer`, `readTimers`) once the read it waits on is held at
the box, every other wait keeping bridge doctor's bound; and the shared
inspection's cases read its deadline on the builder's clock
(`lockedClock`). The record is in `ops/engineering-log.md`: B650 on
2026-11-13, and its rounds 2 and 3 on 2026-11-14.

*The layout check (B796's round 2, 2026-12-04).* The doctor's check of the
roots' layout, serve's own refusal (`manifest.CheckNestedRootLinks`), was a
caller's work (`Bounded`), the loads' kind and their four slots: four checks
held on stalled mounts held back the console doctor's next config load, which
then could not read a repaired config. It is a kind of its own in the roots'
class now (`ProbeRun.Topology`), keyed by the roots in effect, asked of two
roots or more alone (a one-root list submitted a work for nothing), and of the
run `doctor.Run` hands it (`Deps.RootTopology`: bound to the first run, bridge
doctor --fix's second report reused the first answer). A check that gave no
answer says why from its Wait: the class's limit ("could not start"), the run's
stop ("was stopped") or its bound ("did not answer within"); all three read as
a timeout before. A confirmed conflict is the one line that names paths below
the roots' own spelling: the configured roots and the one spelling the edit
derives, to a reader with a shell. The install-layout line's precedent covers
configured paths alone, and its managed skip covers shell advice: a managed
deployment's reader gets a path-free fail that refers to its operator, since
serve will not start. A child a probe found and a filesystem error's words are
never printed. `TestTheConsolesDoctorLoadsItsConfigBesideFourHeldTopologyChecks`,
`TestTheTopologyCheckSaysWhyItGaveNoAnswer`, `TestBridgeDoctorFixChecksTheRootsTopologyAgain`
and `TestTheRemedyFitsTheEditItNames` pin it.

## B650FIX — bridge doctor --fix's second report is a run of its own (2026-11-14)

- **…and each report is a run of its own: `bridge doctor --fix` runs the checks again after its remediations as a new run of the CLI's works (`cliRootProbes.BeginRun()` in `runDoctorReport`), which asks again every root whose probe has ended and joins one still out, whose bound counts from when it began** (2026-11-14, backlog B650FIX). **Don't give a second report the first one's run, which keeps every work it has met, or a new runner, which begins a second work for a root still out.** → History-rules-cli-serve.md

*The hazard.* `runDoctorReport` runs the checks (`doctor.Run`), applies
`--fix`'s remediations (`runFixes`), and runs the checks again, on the same
Deps, so that the report it prints is of what the remediations left. B650 gave
those Deps one run of the CLI's works on the roots (`buildDoctorDepsWith`:
`cliRootProbes.BeginRun()`), and a run keeps every work it has met
(`ProbeRun.met`), so the second report was handed back the first one's root
probes and watch counts, made before the remediations; before B650 every run
of the checks read every root. In production: a config directory that is
enter-only (0100) and is itself a library root fails config-dir, which this
user cannot write, and library-roots, whose listing is refused; `--fix` sets
the directory to 0700; and the second report still failed library-roots with
the first listing's error, so the command exited 1. Nothing was written, and
the next `bridge doctor` was right.

*The fix.* The second report is a new run of the same runner
(`d.RootProbes = cliRootProbes.BeginRun()`), the one every caller's Deps carry
a run of (`doctorCmd` and the launcher's row, both through
`buildDoctorDepsWith`), never a runner of its own. A work that has ended has
left the runner's works, its worker deleting its key before it closes its done
channel, so the new run begins that root's probe afresh. One still out is
joined (`beginOut` returns it), never begun twice, and its bound counts from
when it began, which the first report's wait saw pass, so the second report
sets no wait on it and says at once that the root still has not answered.

*What a run keeps, and what a remediation changes.* A run keeps three kinds of
work, each under its key: a root's probe (the root as configured: its stat,
and of a directory its listing), a root's watch count (its cap and the root,
with the library watcher on: the folders below it, on kqueue with their
entries), and a caller's work (cmd/bridge's load of the config, keyed by its
path and a digest of its bytes and every `BRIDGE_` variable). `runFixes` takes
one action, config-dir's, where that line is not ok and names a directory: an
`os.MkdirAll` of it at 0700, which makes nothing config-dir's own check had not
made in the first run, and an `os.Chmod` to 0700. The roots come from a config
this user read in that directory, so it grants search permission already (one
that does not leaves the config unreadable, config-dir not checked and nothing
remediated), and the Chmod adds read and write permission alone, which
changes no stat and no walk below it. It can change a listing of the directory
itself: what the probe of a root that is the config directory finds (its
listing needs read permission there), what that root's count finds, and what
the count of a root above it finds, whose walk lists it. The new run asks each
of them again, as it asks every other.

*What it leaves.* The config is loaded once, as the Deps are built before
either report, and what the load gave is copied into them
(`ConfigFile.LoadErr`, the roots, the ports), so the second report grades the
same load. No remediation changes the file or the environment, but a load that
did not finish within its bound in the first report and finished afterwards is
still reported as unfinished: retained state outside this fix, which predates
B650 (the Deps were always built once).

*Two limits of the new run.* The second report begins a new probe of every
root whose probe has ended, and the runner begins no work on the roots while
sixteen are out, probes and watch counts together (`beginOut`, `outOfKind`),
so a root the first report probed can be one the second cannot. With the watch
counts begun (Linux or a kqueue platform with its limit read, none on Windows,
and `libraryWatch.enabled`), eight library roots on mounts that do not answer,
each with its probe and an admitted count that stays blocked, and a local root
listed last, whose count the limit holds back in the first report, `--fix`'s
report says the local root "was not checked: 16 earlier probes of the library
roots have not answered yet, and the doctor begins no more until one does",
where a plain `bridge doctor` reads it ok; the exit code is the same,
library-roots failing already for the eight. And the new run is taken from
`cliRootProbes`, not from the runner behind `d.RootProbes`, which a `ProbeRun`
does not expose: the two are one runner only because every caller builds its
Deps through `buildDoctorDepsWith` (`doctorCmd`, the launcher's row), which
the comment at that line says.

*The tests.* `TestBridgeDoctorFixReadsTheRootsAgainForItsSecondReport` (a root
whose first listing is refused, and whose next one answers, is reachable in
what `--fix` prints), `TestBridgeDoctorFixReportsTheRootItsRemediationLetItList`
(the enter-only config directory that is the library's root: its mode 0700
afterwards, config-dir and library-roots ok, its listings refused and then
answered) and `TestBridgeDoctorFixJoinsTheProbeOfARootStillOut` (a held root
joined, the root that answers read again, the probes begun counted once the
root has answered and every work has ended), each through
`bridge doctor --json --fix`, in cmd/bridge. And since B650FIX
`TestTheConsolesDoctorHoldsItsProbesToALimitAcrossConfigChurn` runs its runner
on a clock of its own (`RootProbes.SetClockForTest`, `rootWaitClock`), whose
time moves only at a run's wait on a root, so the wait on each config load ends
by the load's answer: under its real 100 ms bound, its config-file ok past the
probes' limit needed the load within 100 ms of real time. Since round 2 it
counts the probes begun once the roots have answered and every work has ended
(`DrainForTest`): on its clock a run can return before a probe's goroutine
reaches the stat that counts it. The record is in `ops/engineering-log.md`,
B650FIX and its round 2, on 2026-11-14.

## B828 — a state file that holds nothing refuses the start in the bridge's words (2026-11-13)

- **…and a state file that holds nothing, empty or JSON's white space alone (of a file larger than the 16 MiB and one byte it is read to, all that was read, nothing past it read), refuses the node's start before the node is built, whatever `tailscale.hostname` or the auth key says, in the bridge's words (`tsnet.EmptyStateError`, naming no path: a copy of the file keeps the node; moved aside, a new device follows, and what that costs), which serve's tailnet line and `bridge tsnet auth` and `status` (exit 1) print and the console's tile shows in LastError (`tsnetAdminStatus`, from `LastStartError`); Tailscale's own start refuses that file, in words about a TPM-sealed state, and the bridge moves and replaces nothing** (2026-11-13, backlog B828, the review of its brief, and its round 2). **Don't take a state file that holds nothing for no node, build or start the upstream node over it, ask `tailscale.hostname` before it, move, replace or write the file, name a path in its words, count a byte JSON does not skip as nothing, or read past the bound to decide it.** `TestAStateFileThatHoldsNothingRefusesTheStart`, `TestAStateFileThatIsNotThereStillStartsANewNode`, `TestOnlyJSONWhiteSpaceIsAStateThatHoldsNothing`, and cmd/bridge's `TestTheCommandsRefuseAStateFileThatHoldsNothingInTheBridgesWords` and `TestServeRefusesAStateFileThatHoldsNothingInTheBridgesWords` pin it. → History-rules-cli-serve.md

*What upstream does.* tailscale.com v1.104.2's `tsnet.Server.Start`
(tsnet/tsnet.go, 556 to 559; `doInit`, 709 to 714) runs `start` (805), which
starts its logger (875: outside a test binary it writes `tailscaled.log.conf`
and its log buffers into the state dir), its network monitor, its userspace
engine and netstack before it opens its store, `store.New(tsLogf,
<Dir>/tailscaled.state)` (956 to 963). `store.New` (ipn/store/stores.go, 59 to
82) first runs `maybeMigrateLocalStateFile` (259 to 273), which reads the file
and unmarshals it into a map to tell a TPM-sealed file from a plain one: an
empty file, or one of white space alone, fails there with "unexpected end of
JSON input", and the start with `failed to migrate existing TPM-sealed state
file to plaintext format: failed to unmarshal "<the file's path>": unexpected
end of JSON input`. The file store's own tolerance of an empty file
(`NewFileStore`, 157 to 183, Tailscale's issue 895) is never reached that way,
and B749's reading had taken it for upstream's answer ("Upstream's store takes
an empty file for none"). On main a throwaway program ran the bridge's own
Start over an empty file: `tsnet: server start: tsnet: failed to migrate
existing TPM-sealed state file to plaintext format: …`, which serve prints
after `tsnet: bring node up:`, and the state dir gained `tailscaled.log.conf`,
`tailscaled.log1.txt` and `tailscaled.log2.txt`. Upstream's writer syncs the
file before its rename (atomicfile.go, line 45), so an empty file comes from
outside it: a truncation by hand, a copy, a sync tool, a filesystem's repair.

*The choice.* The brief offered (a), the empty file a state that does not
read, and (b), serve moving it aside and starting a new node. Its review bound
(a) as a refusal of the start, not a warning, since a state that does not read
changes only the name and leaves upstream's start to fail, and ruled (b) out:
a new registration is a new device, whose MagicDNS name and certificate can
change, against B749's rules that the node keeps its identity and that the
reading changes nothing. So the start refuses, its words say how to recover
and what that costs, and the bridge does none of it.

*As built.* `readNodeState` answers a file whose bytes are all JSON's white
space (space, tab, carriage return and line feed, what Go's decoder skips; RFC
8259, section 2), none at all included, with `*tsnet.EmptyStateError`
(`WhiteSpace` set where it holds any). `nodeName` returns it before it asks
`tailscale.hostname`, and `startUnlocked` returns it before it builds the
upstream server, so neither the hook before the upstream start nor the
upstream start runs, whatever the hostname or the auth key, and `Start` keeps
it as the last start error. Its words name the file, and its folder by its
role, and say that Tailscale does not start from it, that a copy of the file
keeps the node, that moving the file aside and restarting the bridge gives a
new device, which authenticates as on a first run, takes a new tailnet address
and can take a new MagicDNS name, which paired apps hold, and that the bridge
moves and replaces nothing. They name no path, so the console's tile shows
them as they are (`auth-tls.md`: a console error body names no path). Serve
prints them on its tailnet line (`tsnet: bring node up: … (LAN listener still
active)`), `bridge tsnet auth` and `status` print them and exit 1, and
`tsnetAdminStatus` reads them from `LastStartError` beside
`LogsRequiredError`, where the tile said `tsnet status: tsnet: Status called
before Start`.

*The other states.* A missing file and `{}` are a new node, before and after.
White space alone was a state that does not parse, so the start took the
library's name, said so, and failed in upstream's words as an empty file did;
it is refused with it now. Any other byte, a vertical tab, a form feed, a
no-break space or a byte-order mark among them, is a state that does not
parse, as before (`TestOnlyJSONWhiteSpaceIsAStateThatHoldsNothing` pins the
line). What stays open of the reading is backlog B829 and the follow-ups
B828's report names.

*Red first and the controls.* At a2a3d3fe, main's code under the new tests:
every row of `TestAStateFileThatHoldsNothingRefusesTheStart` red (upstream's
words with the file's path, the node built and started, the hook reached,
`tailscaled.log.conf` in the state dir; the white space rows the library-name
line too), every row of the two cmd/bridge tests red (`tsnet: before start:
the test stopped the node before its upstream start` on each path, and the
tile's `tsnet status: tsnet: Status called before Start`), and
`TestAStateFileThatIsNotThereStillStartsANewNode` green. The node
internal/tsnet stands in for does what upstream's start did there
(`upstreamOverState`), since a test binary's own upstream start skips the
logger. Eight controls, each predicted before it ran, were red where predicted
and nowhere else: the fix removed (every refusal row, the reader's three rows
that hold nothing, every cmd/bridge row), the refusal taken for a state that
does not read (the refusal rows and cmd/bridge's), the refusal asked only
without `tailscale.hostname` (the hostname rows alone), the tile without it
(serve's two rows, on the tile alone), the file moved aside and a new node
started, the brief's (b) (the refusal rows, the state dir's comparison among
their assertions, and cmd/bridge's), the refusal wrapped (the exact words
alone), the line drawn at `bytes.TrimSpace` (the vertical tab, form feed and
no-break space rows) and the upstream node built though never started (the
refusal rows' count of nodes alone). The record is in
`ops/engineering-log.md`, 2026-11-13, B828.

*Round 2: white space past the read's bound.* The reading reads 16 MiB and one
byte at most, and its size guard ran before its white-space check, so a file
of 16 MiB and one byte of white space was "larger than the 16777216 bytes it
is read to", a state that does not read: the start took the library's name,
said so, built the upstream node and ended in upstream's TPM-worded failure,
its logger's file written into the state dir (Codex and Claude on round 1).
The check now comes first, of the same bounded read, its errors and its cap as
they were (a chunked read would lift the cap, which the brief's review ruled
out): where all that was read is white space, the file holds nothing,
`Oversized` set where it is larger than the read, and nothing past it is read.
Its words say the file holds no state in its first 16 MiB, which is as far as
the bridge reads it, and that the bridge does not start the node from it; they
leave out "Tailscale does not start from it", since of such a file the bridge
knows only what it read. The edge: a file with JSON past its first 16 MiB of
white space, which Tailscale might start from, is refused with it, where it
reached upstream before; a state file is a few KiB, so that file is broken
anyway. Anything else in what was read keeps a larger file a state that does
not read, as before. `TestOnlyJSONWhiteSpaceIsAStateThatHoldsNothing`'s rows
at the bound, past it, and past it with an x in its first 16 MiB pin it, each
row that holds nothing driving a start that must be refused before anything is
built (`startRefused`). The row past the bound was red at 88b06153 on the
reader's "is larger than the 16777216 bytes it is read to", the upstream node
built and started and the logger's file in the state dir; three controls, each
predicted, were red where predicted: the check asked only within the bound
(the row past it), `Oversized` set at the bound (the row at it), and the words
without `Oversized` (the row past it). The record is in
`ops/engineering-log.md`, 2026-11-13, B828 round 2.

## B1982 — the built-in node keeps trying until it is up (2026-12-29)

- **…and serve gives the node's start no limit: it ends when the node is up, when the start returns an error, which is final, or when `tsnetFront.run`'s own context ends, as it does at every exit of serve; a sign-in that Tailscale's server holds back for a while (HTTP 429, or 503 with a Retry-After) is no such error, and the same node is waited for again (`waitUntilUp`); one line after `tsnetStartNotice` says that the bridge keeps trying; the log gets a sign-in link and a backend error when they are new and again after an hour (`logLimiter`), a panic or a fatal one always; Settings says "Starting…" (`TailscaleStatus.Starting`), and one fixed sentence for a start that failed, both with what to choose on the Diagnostics page to read the log; and a redacted download loses the link** (2026-12-29, backlog B1982). **Don't give the start a deadline or serve's context, repeat a start that failed, build a new node for a sign-in held back, write the notice once the stop has begun or the start has answered, or let it outlive `bringTsnetUp`; don't hold the limiter's lock across the logger's call, let one limiter serve the links and the errors, or fold a link's digits; and don't put an upstream error, a path, a key or a link in the tile of a node that is starting or whose start failed, words for a start that goes on in `LastError`, or a `BackendState` beside `Starting`.**
  `TestTheEmbeddedNodesStartHasNoLimit`,
  `TestServeTakesUpANodeThatComesUpLate`,
  `TestServeStopsANodeThatKeepsTrying`,
  `TestNothingIsSaidOnceTheStartHasEnded`,
  `TestTheNoticeIsWrittenBeforeTheStartsEndIsTold`,
  `TestNothingIsSaidOnceTheStopHasBegun`, `TestARefusedStartIsFinal`,
  `TestTheTileFollowsTheNodesStart`, `TestTheTwoRefusalsKeepTheirWords` and
  `TestTsnetAuthStillPrintsTheSignInLink` pin it; internal/tsnet's
  `TestStatusOfANodeThatIsNotUp`, `TestASignInLinkIsWrittenOnceAnHour`,
  `TestABackendErrorIsWrittenOnceAnHour`,
  `TestTheLogRemembersSixtyFourErrors`, `TestManyGoroutinesWriteALineOnce` and
  `TestALineIsWrittenOutsideTheLimitersLock` pin the log's half, and
  `TestAHeldBackSignInIsWaitedFor` and `TestTheHeldBackSignInIsUpstreamsWords`
  the sign-in that is held back; and internal/admin's
  `TestTheRedactedDownloadsLoseTheSignInLink`,
  `TestTheSignInLinkRuleTakesTheLinkAlone`,
  `TestTheTailscaleTileSaysOffAfterARestart` and
  `TestTheStartingTileNamesTheExportsChoices` pin the redaction and the tile.

*What was true.* Serve gave the node's start five minutes
(`tsnetStartTimeout`) and closed the node when they were over, and the
goroutine that had started it returned for good. After a power cut the bridge
is up at once, and the internet can take longer than that. Such a bridge
served the home network and stayed off the tailnet until somebody at home
restarted it. A sign-in link opened after the five minutes led to a node that
was gone.

*Why no loop of new starts.* Upstream tries again by itself for as long as its
start lives (tailscale.com v1.106.7). `Up` (tsnet/tsnet.go, 597) returns once
the node runs, once its backend reports an error meant for the user (614), or
once its context ends. The sign-in routine (`authRoutine`,
control/controlclient/auto.go, 315) waits up to about 45 seconds between two
attempts (30, and a random part of it more or less), or as long as the server
asks, and follows one login link until Tailscale gives a new one. It rests
while the host has no network at all, and goes on at once when there is one
again (`SetPaused`, 220). Measured before the change, with this bridge's node
against Tailscale's own stand-in control server: with the server away for 330
seconds, a start that was left alone was up 19 seconds after it came back, and
a link opened after 331 seconds signed the node in at once. New starts in a
loop would each make a new link, and would need a second rule about which
errors may be repeated.

*The context.* The start gets the one `tsnetFront.run` is given, as it is.
`stop` cancels it at every exit of serve. Serve's own context does not do for
this: at an error exit it is live until the teardown is over, so the stop
would wait its whole grace for the start and then give up on it. A start that
has waited for days ends as fast as one that has waited for seconds.

*The notice.* After `tsnetStartNotice`, five minutes, one line on stderr says
that the built-in Tailscale isn't up yet, that the bridge keeps trying, and
where the link is if a sign-in is needed. A timer's function writes it, after
a look at whether the stop has begun or the start has answered. `bringTsnetUp`
stops the timer when the start answers, and where the function runs already it
waits for it. So the line stands before anything that is said of the start's
end, and none can come once the front has ended. The delay is an argument, and
a boot test's comes through `serveOpts.tsnetNotice`.

*What stays final.* Every error the start returns, with the line on stderr it
had: a refused key, a tailnet that requires the logs, a state file that holds
nothing, a folder that can't be written. They come from the setup, which only
a person changes.

*A sign-in held back.* Tailscale's server can answer a sign-in with HTTP 429, or
with 503 and a Retry-After, when there were too many (`doLogin`,
control/controlclient/direct.go, 832). Upstream's routine waits as long as it
is told and tries again, but it also reports the answer as an error meant for
the user, on which `Up` returns. The bridge closed the node there, for good, and that is
the fault this entry is about. So `waitUntilUp` calls `Up` again on the
same node, for as long as the error holds upstream's words for this answer
(`rateLimitedText`, pinned to the source the build resolves). `Up` starts
nothing twice, and it reports each answer once, so nothing spins: against
Tailscale's stand-in control server, three such answers with a Retry-After of
three seconds made four sign-ins and three calls of `Up`, and the node was up
after 9.4 seconds. The code before gave up after 3.1. A stop in between ends the
wait at once.

*The log.* A node that waits for its sign-in prints the link every five
seconds, 17,000 lines a day. One that can't reach Tailscale says so at each
attempt, thousands of lines a day. Now a link, and an error line of the
backend, are written when they are new and again at most once an hour
(`logAgainAfter`), so that somebody who looks a day later still finds them.
`logLimiter` remembers 64 lines and forgets the one written longest ago first.
A node has two of them, for the links and for the errors, so that neither
makes it forget the other. Two error lines are the same where they differ only
in runs of four or more digits, as a port is. A status code and an IPv4
address have shorter ones, so they keep two lines apart. The digits of a link
are never folded: two links can differ in nothing else. The lock covers the
look-up and never the logger's call, since the node prints from many
goroutines and a log that takes one line slowly must not hold the others up. A
panic or a fatal error is always written, and so is each line the node prints
for its user without a link. `AuthURL` is always the latest link, written or
not.

*The tile.* While the node was not up, Settings showed a red "Error" with
"tsnet: Status called before Start". `Status` now answers `ErrNotUp` for such
a node, and `tsnetAdminStatus`, which reads `LastStartError` first as it did,
makes one of two answers of it. Where no start has failed: `starting`, with no
error and no backend state, and the words are the page's. Where one has: one
fixed sentence in `LastError` that sends the reader to the log, but for the
two refusals that have words of their own. Both name the Diagnostics page's
Export logs and what to choose there. Its own choices are warnings of the last
hour, and they stay, while the link is an info line and a failed start's reason
a line without a level, which only "Everything" keeps. Upstream's error is in
neither. It can hold a path, a key or a link, and every signed-in console gets
the tile, where a link lets its reader add this node to a tailnet of their own.
A node that is up and whose status can't be read keeps its answer from before,
`tsnet status:` and the error. The
page's branch for a node that goes off at the next restart comes before the
new one, so it keeps its words.

*The redaction.* A redacted log download and a bug report have
`<sign-in link>` in the place of an address under
`https://login.tailscale.com/`, since they are made to be pasted in public,
and the report's header and the Diagnostics page say so. The plain download
keeps the link, and that is where Settings sends its reader. The rule comes
right after the DAC's two, before which none may run (B882L,
`admin-console.md`).

*What stays as it was.* `bridge tsnet auth` and `status` have their limits,
since somebody waits at a terminal, and `auth` prints the link itself, from
`AuthURL`. The stop's grace, `AbandonStart` and what a stop that gives up does
to the uploads are the same. The addresses `/v1/health` gives out ask for the
backend state "Running", which a node that is starting doesn't have, and the
metrics read the node once it is up.

*Accepted.* A start that fails between the tile's two readings shows as
starting once, and the next reading corrects it. In serve's last moments the
tile can show a node the stop closed as starting, and a start the stop ended
as failed. An address under Tailscale's login host that is no sign-in link,
such as the admin page the `cli` mode's words name, is replaced as well. In an
IPv6 address a group of four decimal digits folds as a port does. And a host
that can't resolve names still writes about fifty lines an hour. Upstream asks
name servers of its own then, six of 46 addresses at each attempt, and logs a
line for each that does not answer. The 64 remembered lines have room for
those.

*Red first and the controls.* The cases came first, with the seams they need
unused. Fourteen of the nineteen tests above were red then, each for its own
reason. The other five can't be: there was no notice to hold back and no lock,
and a refusal was final already. Then twenty-one changes, each made alone to
the fix as committed, its red cases written down before it ran: the limit put
back; the start given `context.Background()`, and serve's context; the notice
not ended with the start, said after the stop, and not joined; every digit
compared, a status code folded, and a link's digits folded; no bound, no hour,
one limiter for both, the lock held across the logger's call, a panic held
back, and the latest link lost where its line is held back; upstream's error
shown, the last start's error not read, the words put into `LastError`, and
`starting` asked first; the redaction's rule left out, and its words. Each
turned exactly those cases red. The record is in
`ops/engineering-log/2026-12/2026-12-29-b1982--fix-b1982-tailscale-keeps-trying.md`.

## B618 — on Windows, bridge logs reads the file the installed bridge writes (2026-11-13)

- **On Windows `bridge logs` and bridge doctor from a shell read the file the installed bridge writes: the service's log (`WindowsLogDirs.ServiceLog`, which `redirectServiceIO` opens) while `packaging.CheckWindowsInstall` finds the service registered, running or not, the user's (DefaultLogPath's) otherwise, one line on stderr naming the one read where both are there; where the check cannot tell, the service's log where it is there, else the user's, either said; the console and its doctor take that choice with "this process is the service" for the check** (2026-11-13, backlog B618; rounds 2 and 3, 2026-11-14). **Don't ask the service manager for more than `SC_MANAGER_CONNECT` and `SERVICE_QUERY_STATUS`, read any failure but `ERROR_SERVICE_DOES_NOT_EXIST` as no service, choose by modification time, take the user's log in silence where the check cannot tell, let the console's doctor ask it, grade a log no path names as an empty path's ok from a shell on Windows, make the service log's path but through `WindowsLogDirs`, name `bridge serve`, `start` or `status` as what writes or checks it, or change macOS's and Linux's words but for two, each pinned here word for word since 2026-11-18: `bridge logs`' hint where the file is not there, "where the bridge's service writes this file, the service manager creates it when it starts the service, so run `bridge start` and retry; where a systemd unit sends the bridge's output to the journal instead, read it with journalctl.", and the doctor's line where no log path was made, "no log file path was made for this process, so there is no file to check".** → History-rules-cli-serve.md

*What was true.* A bridge run as the Windows service writes
`%PROGRAMDATA%\1-bit-bridge\bridge.log`: `main` calls `redirectServiceIO` once
`isWindowsService` says the service manager started it, before serve parses a
flag, and the service runs as LocalSystem, whose `%LOCALAPPDATA%` is under
`C:\Windows\System32\config\systemprofile`. A bridge the Startup-folder
launcher starts at sign-in, or `bridge init`'s start of one (`SpawnDetached`),
writes DefaultLogPath, `%LOCALAPPDATA%\1-bit-bridge\bridge.log`, through
`start … 1>>"<log>" 2>&1`. A bridge run in the foreground, the menu's "Start
now" and init's run in its terminal included, writes neither: it logs to its
terminal. `bridge logs` read DefaultLogPath alone, so on a service install it
said the file did not exist and to run `bridge start` or `bridge serve`, or
showed a file an earlier install left; and the console's log export
(`adminLogPath`, and with it the support bundle's tail and the console's
doctor's `log-file-size` line) offered DefaultLogPath inside the service,
which there is LocalSystem's. `packaging.InstalledKind`, which `bridge start`,
`stop` and `restart` and the menu ask, connects with `mgr.Connect` and opens
with `OpenService`, which ask `SC_MANAGER_ALL_ACCESS` and `SERVICE_ALL_ACCESS`
(x/sys v0.49.0, `svc/mgr/mgr.go` lines 43 and 195): a standard user's connect
is refused, and the probe falls through to the Startup folder, and any failure
of the open reads as no service. `bridge status` reads the invoking user's
config and asks its admin port: it never asks the service.

*The install check.* `packaging.CheckWindowsInstall` connects with
`SC_MANAGER_CONNECT` alone and opens the bridge's service
(`com.acoseac.1-bit-bridge`) with `SERVICE_QUERY_STATUS` alone, which a
standard user holds under the default security Windows gives the manager and a
service `CreateService` registers (Microsoft's "Service Security and Access
Rights"). A service it opens is registered, running or not;
`ERROR_SERVICE_DOES_NOT_EXIST` is not registered; any other failure, a connect
refused or out of reach, a service whose security refuses the open, cannot
tell, and says why. It finds the Startup-folder launcher by its path. The
rights are Microsoft's documentation: legion0 has no Windows and CI's runner
is elevated, so a stand-in that grants a standard user's rights and refuses
more, as Windows does, carries the cases on every host, and windows-latest
holds its constants to x/sys/windows's and asks the real manager.
`InstalledKind` is left as it was: its callers are other commands' (B618's
report names it). Since 2026-12-28 (backlog B1831) it asks this check, with
the same two rights, and answers an error where the check cannot tell.

*As built.* `chooseWindowsLog` decides from the registration and the
directories alone: the service's log while the service is registered, the
user's otherwise, the service's first where the check cannot tell; choosing
the service's needs nothing of the user's path, so a home that cannot be read
leaves only the other unnamed. `openWindowsLog` reads it, names the other in
one line on stderr where that is there too, reads the user's where the check
cannot tell and the service's is not there, saying so, and where it finds no
log names the path it looked at, or both, and what writes it: Services (where
the service shows as `1-bit-bridge`) or `sc.exe query com.acoseac.1-bit-bridge`
for the service, the sign-in launcher, or a foreground run's terminal. The
paths come from `WindowsLogDirs`, `C:\ProgramData` where `PROGRAMDATA` is
empty, as the service took it, and the home's `AppData\Local` where
`LOCALAPPDATA` is, as DefaultLogPath took it; `redirectServiceIO` and
`InstallWindowsService` take the service's folder and file from it and the
service's open from `OpenServiceLog`, and DefaultLogPath's Windows answer is
its `UserLog`. Off Windows `bridge logs` is unchanged, word for word.

*The console.* `consoleLogPath` takes `chooseWindowsLog` with whether its
process runs as the service (`isWindowsService`) for the check: the service's
log inside the service, the user's otherwise, DefaultLogPath off Windows. The
console's doctor builds its report in the serving process and grades that same
file, asking no install check, so a console of a bridge run another way beside
a registered service grades the user's log, the one a bridge its sign-in
launcher started writes (a bridge run in the foreground logs to its terminal,
so that file may be an earlier launch's); bridge doctor run from a shell
grades the log `bridge logs` reads (round 2, below).

*The tests.* cmd/bridge's
`TestBridgeLogsReadsTheServicesLogWhileTheServiceIsRegistered`,
`TestBridgeLogsReadsTheUserLogOfAStartupFolderInstall`,
`TestBridgeLogsSaysWhichLogItReadsWhereTheServiceIsNotRegistered`,
`TestBridgeLogsSaysWhereTheServicesLogWillBe`,
`TestBridgeLogsSaysWhatWritesTheUserLog`,
`TestBridgeLogsReadsTheServicesLogWhereTheCheckCannotTell`,
`TestBridgeLogsChoosesTheServicesLogWithoutTheHome`,
`TestBridgeLogsReadsTheServicesLogWhileTheServiceHoldsIt`,
`TestBridgeLogsOffWindowsIsAsItWas`,
`TestBridgeLogsReadsTheHostsLogThroughItsEntryPoint`,
`TestNoProductionCodeReassignsTheLogsInstallCheck`,
`TestTheConsolesLogIsTheFileItsProcessWrites`,
`TestTheWindowsLogChoiceInWindowsPaths`,
`TestBridgeDoctorFromAShellGradesTheServicesLogWhileItIsRegistered`,
`TestBridgeDoctorFromAShellGradesTheUserLogOfAStartupFolderInstall`,
`TestBridgeDoctorFromAShellSaysWhereTheCheckCannotTell`,
`TestBridgeDoctorSaysWhenTheLogsPathCannotBeMade`,
`TestTheConsolesDoctorGradesItsOwnLogBesideARegisteredService`,
`TestTheDoctorsLogNoteSurvivesItsRendering`,
`TestBridgeDoctorGradesTheHostsLogThroughItsEntryPoint` and
`TestAStoppedServiceIsRegistered`, internal/doctor's
`TestALogNoteIsCarriedWhateverTheLineFinds` and
`TestALogThatCouldNotBeNamedIsNeverTheTerminalsOK`, and internal/packaging's
`TestTheWindowsLogsAreMadeFromTheirDirectories`,
`TestTheUserLogNeedsTheHomeOnlyWithoutLocalAppData`,
`TestTheInstallCheckAsksOnlyWhatAStandardUserHolds`,
`TestTheInstallCheckTellsNotRegisteredFromCannotTell`,
`TestBothInstallArtifactsAreReported`,
`TestOpenServiceLogAppendsAsTheServiceWrites` and, on Windows alone,
`TestTheStandInsRightsAreWindowsOwn`,
`TestTheServiceManagerAnswersTheInstallCheck` and
`TestTheWindowsLogsAreTheHostsOwn` pin it.

*Red first and the controls.* At 779bdfc3, the tests over main's selection,
every case where the selection changes was red, the first on "bridge logs
printed "a line of a bridge its sign-in launcher started\n" want "the
service's first line\nthe service's last line\n"", and the Startup-folder,
macOS and Linux and host entry-point guards were green. Eleven controls, each
predicted before it ran, were red where predicted and nowhere else, among
them the brief's: `openLog`'s Windows call site back to DefaultLogPath alone.
The record is in `ops/engineering-log.md`, 2026-11-13, B618.

*Round 2: bridge doctor from a shell.* `buildDoctorDepsWith` had set
`LogPath: adminLogPath()` for both doctors: the console's choice, which asks
whether the process runs as the service, and bridge doctor run from a shell
never does, so on a service install it graded the user's log while `bridge
logs` and the console inside the service read the service's. The builder takes
`doctorLogs` now, its seam on every host: a `logsHost` (the platform, the
directories and the install check) and whether the console's doctor asks.
Bridge doctor's line grades the log `bridge logs` reads (`shellDoctorLog`: the
install check, its "cannot tell" rule and its fallbacks); the console's
doctor's (`adminDoctorRunnerFor`) the one its own process's export offers,
asking no check, so a console of a bridge run another way beside a registered
service grades the user's log, the one a bridge its sign-in launcher started
writes. Where the check cannot tell, the line says so after its summary
(`doctor.Deps.LogNote`), ok or not: the table prints a hint under a warn or a
fail alone, and `--json` and the console carry the summary too. With neither
log there, and where a log's path cannot be made, the line is a warn saying why
(`doctor.Deps.LogUnresolved`), never the ok "no log file configured (logs go to
the terminal)" that the empty path it got had read as, in the console's doctor
and off Windows too, where round 3 put that ok back (below). A stat that fails
otherwise than for a file not there
leaves the service's log chosen, for the line to say why it cannot be graded,
as `bridge logs` says why it cannot open it. `TestAStoppedServiceIsRegistered`
could not fail in internal/packaging, where the check asks no service's state:
it moved to cmd/bridge under its name, where a stopped service's log, older
than the user's, must be the one read and graded, and the stand-in keeps
registered names alone. The entry points take their install check from
`logsInstallCheck`, which their tests set, so no host's service manager decides
them. At 9fd10270, the seams over round 1's selection, every case where it
changes was red, the first on "the log-file-size line is ok "48 B
(…/AppData/Local/1-bit-bridge/bridge.log)" … want ok "49 B
(…/ProgramData/1-bit-bridge/bridge.log)"", and the Startup-folder, console and
entry-point guards were green. Eight controls, each predicted before it ran,
were red where predicted, the brief's among them (the shell's choice back to the
old `adminLogPath()`), and one was red once more than predicted: bridge logs
reading the newer of two logs also read the user's where the service's was not
there, which `TestBridgeLogsSaysWhereTheServicesLogWillBe` refuses. The record
is in `ops/engineering-log.md`, 2026-11-14, B618 round 2.

*Round 3: the warn where the brief put it.* Round 2's warn for a log whose path
cannot be made reached the console's doctor and every platform, where the brief
had put it in bridge doctor from a shell on Windows alone, and changed what
Linux and macOS print there (`env -u HOME bridge doctor` warned). Off Windows
(`shellDoctorLog`) and in the console's doctor (`doctorLogs.choose`, over
`consoleLogPath`, into which round 2's `consoleLog` folds back, its error read
by nobody now), a path that cannot be made names no file again, the terminal's
ok, as `adminLogPath` answers the console's export; the Windows shell's
branches keep `doctor.Deps.LogUnresolved`. The console and off-Windows rows of
`TestBridgeDoctorSaysWhenTheLogsPathCannotBeMade` and the new off-Windows and
console rows of `TestTheDoctorsLogNoteSurvivesItsRendering` want that ok, their
Windows rows the warn, and `requireLogLine` refuses the terminal's ok only where
the line it wants is another. `adminDoctorRunnerFor` takes the logs host its
line reads from its caller (`hostLogs` from serve and `adminDoctorRunner`) and
sets the console flag itself, so
`TestTheConsolesDoctorGradesItsOwnLogBesideARegisteredService` runs the
console's doctor as serve wires it, and is red with the flag dropped.
`logsInstallCheck` stays, and `TestNoProductionCodeReassignsTheLogsInstallCheck`
holds it to its one declaration, `packaging.CheckWindowsInstall`, which no
production code assigns or takes the address of. At 18289911, the cases over
round 2's branches, every case that wants the ok was red, the first on "the
log-file-size line is warn "not checked: the log's path cannot be made
(%USERPROFILE% is not defined)" … want ok "no log file configured (logs go to
the terminal)"", and the guards were green. Eight controls, each predicted
before it ran, were red where predicted and nowhere else, among them the
brief's: `console: true` dropped from `adminDoctorRunnerFor`. The record is in
`ops/engineering-log.md`, 2026-11-14, B618 round 3.

*B618FU (2026-11-18): the pin sees every way to change the seam, and two
corrections.* `TestNoProductionCodeReassignsTheLogsInstallCheck` tested bare
identifiers alone and no declaration's type, so five ways to change
`logsInstallCheck` passed it: an assignment through parentheses
(`(logsInstallCheck) = f`), an address taken through them
(`p := &(logsInstallCheck)`), a range clause's value over a slice
(`for _, logsInstallCheck = range fs`), its key over an `iter.Seq`
(`for logsInstallCheck = range seq`), and a declaration that gives the seam a
named type
(`var logsInstallCheck installCheck = packaging.CheckWindowsInstall`), whose
method with a pointer receiver, called as `logsInstallCheck.set(f)`, takes its
address with no `&` written. Its walk of a file is one helper now,
`seamFindingsIn`, which the pin and the table test both call: it takes an
identifier's parentheses off before it compares it (`isSeamIdent`, false for
the key or the value a range clause leaves out), reads a range clause's key and
value as it reads an assignment's left side (with either token, `=` and `:=`,
until the lexical-scope paragraph below, since which a `:=` declares a local
and is no finding), and finds a
declaration that writes the seam a type other than an unnamed function type
(`seamDeclaredWithAType`, reported in a message of its own): a named type, a
selector or a generic instantiation may be a defined type with a pointer
method, while an unnamed function type, written bare or in parentheses, has no
methods and is no finding (`isUnnamedFuncType`, since 2026-11-18; until then
every written type was one, for a reason an unnamed function type cannot
give); the pin keeps its glob,
`goToolIgnores`, its two guards and its other messages. `TestTheLogsInstallCheckPinSeesEachWayToChangeIt`
parses planted files, each declaring the seam once as `logs.go` does but where
its row is about the declaration: each of the five forms, and of the three the
pin caught (an assignment, an address taken, a declaration of another value),
is one finding of its kind on the line planted, and a file that only reads the
seam (a call, a copy, a comparison with nil, a named type's pointer method used
on another variable) has none, nor, since 2026-11-18, has one that declares it
with an unnamed function type written, bare or in parentheses. Two claims were
corrected with it. This entry's
rule forbade grading a log no path names as the terminal's ok from a shell,
where round 3 gives that ok off Windows on purpose: it says from a shell on
Windows now, in `cli-serve.md` and above. And *The console* and round 2 said a
console of a bridge run another way beside a registered service grades the log
it writes, where a bridge run in the foreground writes none: it grades the
user's log, which may be an earlier launch's, and the docs of `consoleLogPath`,
`doctorLogs` and `adminDoctorRunnerFor` say so. The record is in
`ops/engineering-log.md`, 2026-11-18, B618FU.

*The hints (2026-11-18).* Off Windows, where DefaultLogPath is not there,
`bridge logs` said "the file is created on first service start; run `bridge
start` (or `bridge serve` in the foreground) and retry.", though a bridge run
in the foreground logs to its terminal and writes no file: it says now that
the service manager creates the file when it starts the bridge's service, and
to run `bridge start` and retry, and the rule keeps macOS's and Linux's other
words. The console's reason for an empty log path said the bridge "logs to the
terminal it was started from", where the path is empty wherever the process
has no home directory, as a system unit without `User=` has none (systemd sets
`$HOME` only where `User=` is set, systemd.exec(5)) while its output goes to
the journal or a file its unit names: the reason says that the path could not
be made, and where the output goes. The record is in `ops/engineering-log.md`,
2026-11-18, the foreground hints. (*The three sentences again*, below, rewords
the hint and the reason, and the doctor's line beside them.)

*The pin reads the seam by lexical scope (2026-11-18).* `seamFindingsIn`
compared names alone, so a local of the seam's name was a finding: a `:=`, a
range clause's `:=`, a later `=` to that local, its address, and a function's
`var`, which it also counted among the package's declarations. Both tests
parse each file with its identifiers resolved (no
`parser.SkipObjectResolution`), and an identifier is the seam only where the
parser's resolution of the file's lexical scopes gives it the package's
variable: the object of the file's own top-level declaration where the file
declares the seam, and none where another file does, since the parser leaves an
identifier no scope of the file declares unresolved (`isSeamIdent` compares
`Ident.Obj` with `File.Scope.Lookup`); only the file's top-level value specs
declare it (its `var` specs alone since *The case lists*, below). A local
declared by `:=` or `var`, as a parameter, a result or a receiver, or by a
range, type switch or select clause resolves to itself, and past its scope, or
on the right of the `:=` that declares it, whose scope has not begun there, the
name is the package's variable again (the pin read an identifier in a type
switch's case type list as the guard's local, as the parser binds it, until
*The case lists*, below). go/types is not the
tool: the pin reads every platform's files, which do not type-check as one
package, and the table's planted files import what they do not use. Twelve rows
hold it, red over the old pin. The record is in `ops/engineering-log.md`,
2026-11-18, bridge lows 4.

*The three sentences again (2026-11-18).* The hints above still said more than
the code. Off Windows, `bridge logs`' hint told every reader that the service
manager creates the file and to run `bridge start` and retry, which holds only
where the bridge's service writes that file, as the units `bridge init` installs
do: a systemd unit that sends the bridge's output to the journal leaves it
absent for good, and that output is read with journalctl. The hint says both,
in one sentence printed on both systems, with no branch by system. The doctor's
line for an empty path said "no log file configured (logs go to the terminal)",
and the path is empty where it could not be made, in a process with no home
directory that a terminal or a service manager may have started, and in `bridge
init`'s preflight, which names no log: the line says "no log file path was made
for this process, so there is no file to check", which holds in both. The
console's reason for an empty path named a cause and where the output goes,
which the console, handed an empty path and no cause, does not know: it says
"no log file path could be made for this process". The rule's bolded sentence
pins both of macOS's and Linux's changed sentences word for word, so a later
rewording is no change the rule excuses, and calls the doctor's ok for an empty
path by that name. `TestBridgeLogsOffWindowsIsAsItWas`,
`TestCheckLogSizeQuietWhenAbsent` and cmd/bridge's doctor log tests hold the
two, and `TestLogStatusUnavailableExplainsWhy` and
`TestLogBundleWorksWithoutALogFile` the console's reason. The record is in
`ops/engineering-log.md`, 2026-11-18, bridge lows 4.

*The case lists (2026-11-18).* The parser's resolution departs from the
language's scopes, for an identifier the pin reads, in a place the pin had
taken as it was: go/parser's resolver walks a type switch's clauses in the scope where it declared the
switch's guard, and resolves each clause's type list there (go1.27.3
`src/go/parser/resolver.go` 344-348, 371-384), while the language declares the
guard's variable in each clause's body alone, so that in a list the name is
what it is around the switch. `switch logsInstallCheck := v.(type) { case
[unsafe.Sizeof(&logsInstallCheck)]byte: … }` takes the package variable's
address in its list, as go/types resolves it, and the pin read it as the
guard's local. `seamFindingsIn` takes the file's source now, and
`caseListBindings` reads each identifier of the seam's name that the parser
bound to the guard of a type switch whose case lists hold it
(`caseListGuards`, the guards of a switch inside another's list among them):
it is the seam where the parser, given the source again with those guards'
names blanked, which then declare nothing, resolves it to the package's
variable. So the name is read past those guards alone, and a parameter, a
local, the switch's initializer or an outer type switch's case variable of its
name keeps it. And only the file's top-level `var` specs declare the seam: a
top-level `const` of its name had counted as its declaration and as a finding
that it declares something other than `packaging.CheckWindowsInstall`, while a
top-level type, const or func of the name, or an import, is no variable, takes
no write and no `&`, and compiles beside no declaration of the seam, so none
is a declaration of it or a finding. Thirteen rows hold it: the seam's address
in a case list, with the seam declared in the file and in a file that does not
declare it, and in the list of a type switch inside another's, each red over
the old pin, and the `const` row red too; nine guards green over both (a
parameter's, a local's, the initializer's and an outer case variable's address
in a case list; a top-level type, func and import of the name; a composite
literal's key of the name, no finding, and the seam's address in a composite
literal's value, one). The rule's line names no scope rule and is unchanged.
The record is in
`ops/engineering-log/2026-11/2026-11-18-bridge-lows-5--fix-bridge-lows5-1118.md`.

## B927 — a restore reads its whole snapshot before its first write (2026-12-03)

- **…and a restore's context stops it before its first write (the lock's wait, each read of the snapshot, all made first), never a write, nor a wait on a stalled destination** (2026-12-03, B927). **Don't read the snapshot after the first write.** Every read of the snapshot comes before the first write, each on a worker the restore gives up `StopWriteBound` after its context ends (`backup.readFirst`): the migration probe, the database's admission stat, the console account, the player's identity, its DSD state, the reservation's snapshot half and its bound, each file's stat, bridge.yaml's bytes and every copy staged beside its target. A stop seen right after a read's answer refuses too, nothing restored and every lock let go by the defers in place; once the last read has answered the restore runs to its end, its writes in their order, the live database's `-wal` and `-shm` going only once its stage has answered whole. The bound is a stalled snapshot's beside a destination that answers, whose waits (the locks, their unlocks) it does not stop. Don't let a read's worker write, rename or remove anything of the destination but its own staging file, take a read's answer once the stop has come, stage a copy before the config's check, or stop the restore between two writes.
  `TestARestoreStoppedAtAReadThatDoesNotAnswerWritesNothing`,
  `TestARestoreStoppedOnceItsLastReadHasAnsweredRunsToItsEnd`,
  `TestADatabaseThatCannotBeReadLeavesTheLiveOneAndItsSidecars`,
  `TestARestoreStagesATargetWhoseDirectoryIsNotThereYet`,
  `TestAConfigChangedWhileTheDatabaseIsStagedRefusesTheRestore`,
  `TestAFloorlessSnapshotOfThisBridgeIsRefusedBeforeTheRestoresRecord`,
  `TestAManifestThatListsAFileTwiceRestoresItOnce`,
  `TestAnAccountThatAppearsBetweenItsReadAndItsStatRefusesBeforeAnyWrite`,
  `TestAConfigChangeOutranksAnAccountThatAppeared`,
  `TestAListedAccountTheSnapshotDoesNotHoldIsSkipped` and
  cmd/bridge's `TestBridgeRestoreStoppedInItsDatabasesStageSaysWhatItLeaves`
  pin it.

*What was true.* `bridge restore` handed the command's signal context to
`RestoreWithOptions`, which used it for the wait for the snapshot folder's
lock alone (B826's `holdSource`). Once that lock was held the restore held
the store's lifetime lock, the folder's, the install marker's (where it
replaces the database) and bridge.yaml's, and read the snapshot with no bound
and no stop: the migration probe, the console account, the player's identity
and its DSD state before its first write (the install marker's record), and
the reservation's snapshot half, each file's stat, bridge.yaml and every
copy, the database's included, after it. A snapshot on a mount that stopped
answering parked a read in the kernel, which no Ctrl-C ended: only a kill did.
And for `bridge.db` the live `-wal` and `-shm` went before the copy read the
snapshot's database, so a read that failed there left the live database
without the frames its WAL held, for a source never read whole.

*The extension.* The contract stays: a restore stopped between two writes
would leave the install half restored, so its context never stops a write.
What it stops grew from the lock's wait to everything before the first
write, every read of the snapshot now among it. Each read runs on a worker
(`readFirst`) that writes nothing of the destination but a staging file of
its own (`stageCopy`, in the target's directory, or in its nearest ancestor
that is there while the directory is not, the directory made at the file's
turn); the restore waits for it until its context ends, then `StopWriteBound`
more, as `awaitSourceWorker` waits, without its watchdog (a large database
read from a slow mount is legitimate), and then refuses, naming the read and
the staging file it was writing, which the worker removes when its read
returns and which the process's end may leave. A stop seen before a read
begins, or right after its answer, refuses alike, whatever the read answered;
a copy's stage reads through an unpaced pacer, so a stop ends it between two
chunks. Each stage handed over is the restore's, removed on any return before
its rename; one whose hand-over loses to the give-up is its worker's to
remove. The migration probe's own errors are still read as nothing to
migrate, its give-up never. The config is compared before any stage is made,
where the targets may no longer be its, and again once the last read has
answered. The reservation's bound for a floorless snapshot of this bridge
(`floorlessSnapshotBound`) moved with its read: its refusal now comes before
the record and the seal's completion, ahead of a seal that would fail.

*What it does not cover.* Snapshots live under the data directory by
default, so a snapshot and its destination can share the stalled mount: the
config's and the install marker's unlocks, the store's, and every write touch
the destination synchronously, and are not stopped. The snapshot folder's
unlock stays as B826 left it, bounded by `releaseBound`, the folder marked in
this process past it. Nothing checks free space first: every stage exists at
once before the first rename, beside the live files and their sidecars.
The record is in
`ops/engineering-log/2026-12/2026-12-03-b927--fix-b927-restore-reads-first.md`.

## B1178 — a restore replaces the database only in the directory it was started on (2026-12-23)

- **…and a restore given its data directory's identity (`Targets.DataDir` and `DataDirID`, which bridge restore gives), its database directly in that directory, replaces it through the directory it was started on, opened as an `os.Root` and checked by a handle of its own before the promotion's first step, whatever the path leads to by then; the settle alone goes by path, as SQLite opens a database, so its answer is no evidence for the held directory's `-journal` and `-wal`** (2026-12-23, backlog B1178). **Don't go back to a removal or a rename by path there, take a settle by path for evidence of another directory's files, remove the staged copy by path once the promotion has it, or write the epoch with no comparison before it.**
  `TestEachStepOfARestoreGivenItsDirectoryRunsOnce`,
  `TestARestoreKeepsToTheDirectoryItWasStartedOn`,
  `TestARestoreGivenItsDirectoryEndsAsOneByPath`,
  `TestAHeldDirectorysSidecarsAreAskedThemselves`,
  `TestADatabaseIsDirectlyInItsDataDirectoryHoweverItIsSpelled`,
  `TestAPromotionWaitsOnNoNamedPipeInItsDirectorysPlace`,
  `TestAJournalSwappedAfterItsLookIsRefused` and
  `TestAFileUnderTheStagedCopysNameOutlivesThePromotion` pin it.

*What was true.* `bridge restore` samples its data directory's identity
through a handle before its lock and asks the path again after the prompt
(B1167, `stillAt`). From there `promoteDatabase` worked by path: the settle,
the removals of `-wal`, `-shm` and `-journal`, the directory's sync and the
rename. Where the path led to another directory by then (a link repointed, a
mount, a directory renamed and another put in its place), the removals were
made there: that directory's `-wal`, with the commits it held, was gone
before the rename failed for want of the staged copy. Where it led elsewhere
only while the settle ran, the settle's answer was of the other directory's
database, and the restore then removed the `-wal` of the one it was started
on, unsettled. And the new epoch was written into whatever database the path
named once the snapshot's was in place.

*The held directory.* With both fields set and the database directly in
`DataDir`, where `manifest.DefaultDBPath` puts it, the promotion opens the
directory before the `beforeDatabaseCopy` hook and compares a handle opened
through the root with the identity (`heldIs`), as the waveform-only repair
does (B652). The path is not asked there: it may lead back by then. An open
root keeps its directory, so no other can take that identity while it is
open, and each later comparison asks the path against `DataDirID`
(`fsutil.DirStillIs`). Directly in it means that the database's `filepath.Dir`
is that of its name joined to `DataDir` (`directlyIn`): a share's root,
`\\host\share`, gets a separator at its end from `filepath.Dir` and none from
`filepath.Clean`. `fsutil.OpenRoot` opens the directory, on unix as `dir/.`, so
that what is no directory is refused before it is opened; `os.OpenRoot` waits on
a named pipe for ever, the restore's locks held. Messages name the directory as
if `dir` itself were opened. On Windows Go opens the root with no delete
sharing, so the system refuses to rename or remove that directory while the
restore holds it; a link or a junction that leads to it can still be repointed.

*What goes through it.* The look at the staged copy, which must be there as a
regular file; the first look at the database, so a symbolic link at its name
is still replaced without a settle; the three removals, for which a test's
`removeSidecar` still stands in, given the whole path; the sync
(`atomicwrite.SyncRoot`, with `SyncDirectory`'s answers); and the rename
(`atomicwrite.RenameInRootCtx`, then `CommitInRoot`, which is
`commitDirEntry`'s sync with its one warning a process, and never fails a
rename that has landed). Their errors take the operation and the whole path
the same step by path gives, so a refusal reads as it did (`asByPath`). On
Windows a look through a root opens the entry, which `os.Lstat` does not, so
the promotion's looks are asked again while another process holds it.

*The settle.* It is as it was, by path. After it, on every branch, the path is
compared with the held directory, and that refusal comes ahead of the
settle's own answer, which may be of another directory. A path that led
elsewhere for the settle alone passes the comparison, so a settle that
answered nil is followed by its own questions asked of the held directory
(`manifest.SettledIn`): the `-journal` not there, or a regular file
`journalVerdict` passes, and the `-wal` not there or empty. Each name is
looked at before it is opened, since an open through a root follows a link
that stays inside it. The `-journal`'s open never waits on a named pipe put
there by then (`fsutil.OpenAsFileIn`). It refuses where the name is gone, and
where another process has a lease on the file: `OpenAsFile`'s second open of
such a file could wait. What it opened must be a regular file and the one looked
at, and the name, looked at once more, must still be that file and no link to
it; what changes after that last look is not seen. A database SQLite calls
damaged keeps its branch once the path has been compared: the warning, the
three removals and the replacement. A refusal over what its `-wal` holds would
leave a damaged database that no restore can replace, since one usually lies
beside it. A name with no database, or with what is no regular file, has no
settle and none of these questions.

*The staged copy.* It leaves the restore's `staged` map, whose copies the
restore's defer removes by path, before the directory is opened, and every
return from its check to the rename removes it through the root. Once the
rename has landed, what has that name is another's and stays. Where the
directory cannot be opened, or is another one, nothing is removed, by path or
otherwise: the copy stays where it was made and the refusal names it.

*The epoch.* `mintRestoredEpoch` compares the path first, for a caller that
gives both fields. Where it leads elsewhere, nothing is opened, and the error
says that the snapshot's database is in place, that the data directory's path
leads to another directory and that the new backup epoch was not written: the
restored database keeps the snapshot's.

*What stays open* (backlog B1178), each where the path moves while the restore
runs: the settle's own work by path, which is its removal of a sidecar name
that is no regular file and SQLite's open; a path that leads elsewhere during
the settle alone and finds a damaged database there, which is taken for the
held directory's, whose `-wal` then goes as a damaged database's does; the
epoch's opens and its two removals, once the path has been compared; the
staging of the copies and every other file a restore writes, bridge.yaml
among them; and the two locks taken through the path (*A restore refuses a
snapshot config that selects another data dir*, above). A caller that gives
no identity keeps the path form on every step; one whose database is not
directly in the directory it names keeps it for the whole promotion, and has
the path compared before the epoch alone.
The record is in
`ops/engineering-log/2026-12/2026-12-23-b1178--fix-b1178-restore-keeps-its-directory.md`.

## B1812 — a restore says when its settings lead the next start to another TLS pair (2026-12-28)

- **A restore writes the TLS pair where the config in place before it keeps one, never where the snapshot's `bridge.yaml` says; once it is done it asks where the `bridge.yaml` now in place leads the next start (`afterRestore`), and where that is not this install's pair, by its paths or byte for byte, it says, in place of "Start the bridge service.", not to start yet, what is at both places, what a start now does and how to keep the pair** (2026-12-28, backlog B1812). **Don't refuse such a restore, write or move the pair where the snapshot says or edit `bridge.yaml` for it, change the one line a restore ends with where the settings lead to the pair or this install has no whole pair, read anything before "Restore complete." is out or but through `readBounded`, read one of the four files but through `readSmallFile`, forecast a start over a file that could not be read, or print anything of the key.**
  `TestBridgeRestoreSaysItsSettingsLookElsewhereForThePair`,
  `TestBridgeRestoreEndsAsBeforeWhereItsSettingsLeadToThePair`,
  `TestBridgeRestoreOfASnapshotWithoutThePair`,
  `TestARefusedBridgeRestoreSaysNothingOfThePair`,
  `TestBridgeRestoreNamesItsConfigByItsFullPath`,
  `TestBridgeRestoreSaysItIsCompleteBeforeItLooksForThePair`,
  `TestBridgeRestoreReadsNoFileOverOneMiBWhereItsSettingsLook` and
  `TestBridgeRestoreEndsBesideANamedPipeWhereItsSettingsLook` pin it.

*What was true.* `buildRestoreTargets` takes the pair's two destinations from
the config in place before the restore. The restore then puts back the
snapshot's `bridge.yaml`, which can name other paths, and said to start the
bridge either way. The next start asks that file (`resolveCertPaths`, then
`servertls.LoadOrGenerateWithOptions`). With nothing at its paths it makes a
new pair there, the folder included, and the phones, which pinned the old
certificate, refused the bridge, while the right pair lay unused where the
restore had put it. It ended so with paths of its own on the machine that is
gone and none here, the other way round, and with two different places.

*What the restore does not do.* It goes through as before, with exit code 0:
on the same machine the old pair is often still in place, and then the start is
right. It does not write the pair where the snapshot's settings say. The caller
chooses a restore's destinations (`backup.Targets`), and a snapshot that chose
them could replace the key of another program. And it corrects nothing by
itself: another program may look after the files the settings name, so which
pair is right is the operator's decision.

*When it speaks.* It loads the file the restore wrote, as the start will, and
compares its two paths with the two targets. A load gives both as full paths,
so the file's spelling of them makes no difference. Where they differ it
compares the files: a link to each of the two, or the pair still in place, is no
fault. It keeps to the old line where the settings do not load, since the start
names that fault itself, and where one of this install's two files is not there
or cannot be read, since there is then no pair to point to. The load is
`loadCLIConfig`'s, given the path already resolved:
`TestNoSubcommandTailBypassesLoadCLIConfig` refuses `config.Load` here, and its
list of exceptions takes whole files.

*What it says.* What is at each of the settings' two paths; where the pair is;
what a start now does; and one instruction, both settings set to the pair's two
paths, which is right in every case. "Or remove both settings" is not: on an
install with paths of its own the data directory is not where the pair is. With
two files there the forecast says that a start uses them or fails, since the
start refuses a key that does not match its certificate and the restore does
not check that. A file that could not be read gets no forecast. Only where
another certificate is at the settings' path does it say to check first which
one the phones know, with `bridge cert info --config` and the config quoted for
a shell: macOS's default folder has a space in its name.

*The reads.* The command holds the data directory's lock and the store's until
it returns, and the paths come from a file that was just restored, so each can
be a named pipe or lie on a mount that does not answer. `readSmallFile` refuses
a pipe, and a file of more than 1 MiB. Every read goes through `readBounded`,
the load of the settings too, since it resolves the library folders where
`upscale.variantsDir` or `upscale.tempDir` is set. They share five seconds, and
each one left after that has two more (`backup.StopWriteBound`), so the look
ends within about 15 seconds whatever hangs. No answer reads as a file that
could not be read, and for the load as settings that do not load. "Restore
complete." is out before the first of them.

*What it does not see.* A pair here whose key does not match its certificate,
and half a pair in the snapshot. A file that changes between the look and the
start. The same certificate written as another text, which it calls another one.
A warning that a load of the settings logs now comes up once more on stderr,
after the restore.
The record is in
`ops/engineering-log/2026-12/2026-12-28-b1812--fix-b1812-restore-tls-notice.md`.

## B1867 — a question of the menu or of `bridge init` ends on Ctrl-C and on a plain kill (2026-12-27)

- **A question of the launcher menu or of `bridge init` is printed and read through `atPrompt` (`cmd/bridge/prompt.go`), which registers SIGINT and SIGTERM for that question alone, before it prints, ends the process with 130 or 143 on one, and never returns once it has taken one; `main`'s registration for every command stays** (2026-12-27, backlog B1867). **Don't print or read a question of theirs outside it, run one inside another, let one answer once a signal is taken, or drop the wait for its goroutine or the last look after `signal.Stop`.**
  `TestASignalEndsInitAtItsQuestions`,
  `TestASignalAtTheOverwriteQuestionKeepsTheConfig`,
  `TestASignalEndsTheMenu`,
  `TestCtrlCStopsTheMenusBridgeAndTheNextSignalEndsTheMenu`,
  `TestAQuestionThatTookASignalNeverAnswers`,
  `TestASignalAsTheQuestionGivesItsChannelBackEndsTheProcess`,
  `TestEveryQuestionIsAskedWithItsOwnSignals` and
  `TestAQuestionWaitsForTheSignalThatEndedItsRead` pin it.

*What was true.* `main` registers both signals for every command
(`signal.NotifyContext`), since `scan`, `analyze`, `upscale` and others stop
by that context. From then on neither signal ends the process by itself, and
a read of stdin knows nothing of a context. So at the menu and at init's
questions Ctrl-C did nothing, and neither did a plain `kill`. Enter, pressed
next to get out, took the question's default, and at init's last question the
default starts the bridge. On Windows a Ctrl-C can end the read of a console
with no input, and `ask` and `confirm` then took the default by themselves.
`menuLoop`'s comment said that Go's default handling ends the process there.

*A registration for each question.* It is made before the question prints, so
the question's text on the screen means that its signals work. A signal that
came earlier, during init's work or to a bridge the menu ran, never ends a
later question, unless Go's own dispatch, which hands signals on from a
goroutine of its own, still had it in hand as the question registered.
`main`'s registration stays: without it a signal would end `scan` and the
others where they stand, and init halfway through a certificate or its
config. At its questions init has no config and no certificate half written.
At those about the library folder, an existing config and the display name it
has begun neither, though its checks may have made the config directory; at
those about how to start the bridge and whether to start it now, the config
and the TLS pair are whole and no service work has begun.

*Once a signal is taken.* `atPrompt` never returns: its caller would write a
file or start a bridge while the exit is on its way. The read can end at the
moment a signal comes. So once it has ended, `atPrompt` waits for its
goroutine, which may have taken the signal, gives the channel back
(`signal.Stop`, after which nothing more enters it) and looks in it once more.
The newline before the exit goes to stderr, and only where stderr is a
terminal: a pipe nobody reads can be full, and would hold the exit up. A
terminal whose output is held (Ctrl-S) holds a plain `kill`'s exit up until it
is let go.

*Windows.* A Ctrl-C there can end the read of a console, with an error and no
input, a moment before the signal arrives. After such a read `atPrompt` waits
up to a second for it, on Windows alone and only where stdin is a terminal. A
signal later than that finds the question's default taken, as before. An end
of input typed there takes the default after that second.

*What stays as it was.* The cause `main` puts in its context, which
`restore_root.go` prints. The two scopes in which serve runs, from the menu
(`actStartNow`) and at init's end (`finishInit`): there a signal stops the
bridge, and the menu comes back where the menu had started it. A piped or
closed stdin. A signal between two questions, which `main`'s registration
alone takes, so init goes on to the next one. And the questions of the other
commands, which are not `atPrompt`'s: `restore`, `cert rotate`,
`reset-player`, `update`, `tsnet logout`, `manifest clear-missing` and the DSD
test, and the password question of `admin reset-password`, where a read that
is killed leaves the terminal without echo.
The record is in
`ops/engineering-log/2026-12/2026-12-27-b1867--fix-b1867-prompt-signals.md`.

- **At its start and after every full scan serve makes the album list, the
  album covers and the first page of Folders ready, each in a worker of its
  own (`KeepCatalogWarm`, `RunCoversAhead`, `keepFolderRootReady`)**
  (2026-12-30, backlog B1997). `startCatalogInvalidator` takes a full scan's
  nudge and calls `LibraryScanned`, which moves the catalog's epoch then and
  there and leaves one request for a warm at most; then it passes the nudge
  on to the worker for Folders. That loop never waits for either: a scan that
  ends during a build has to move the epoch at once, or that build, of the
  library before the scan, would be stored as current. **A kept answer of
  Folders does not outlive the end of a full scan**, also of one that changed
  nothing: the catalog's epoch is one of the facts it goes by
  (`folderFacts`). So whoever opens Folders between that end and the end of
  `PrepareFolderRoot` computes the page anew, about 1 s over 22,000 songs on
  a Raspberry Pi 400. Behind the catalog's build, 4.7 s there, that time
  would be longer, so the page has a worker of its own. The covers have one
  since a first pass takes minutes, which the next build must not wait for;
  each warm asks for a pass as it ends. All three read the store, so all run
  on `scanCtx` and are joined through `bgWriters` before the store closes.
  Until 2026-12-29 the catalog was warmed at the start alone, and whoever
  opened the player first after a full scan waited for the whole fold.
  **Don't make one of them ahead in the loop that moves the catalog's epoch
  or make that loop wait for one, make the first page of Folders wait for the
  catalog's build, put a pass over the covers in front of a build, or leave a
  worker unjoined at shutdown.**
  (`TestServeJoinsItsWorkersAhead`,
  `TestServeHasAlbumCoversReadyWithNobodyAsking`,
  `TestTheFirstPageOfFoldersIsReadyAfterAStart`,
  `TestServePreparesTheFirstPageOfFoldersAfterEveryFullScan` and
  `TestNothingIsPreparedOnceServeStops` pin it.)

## The bridge is held to its TCP ports before it does anything else (2027-01-02)

- **`main()` begins with `listenlock.Hold()`: where `BRIDGE_TCP_LISTEN_PORTS`
  names the TCP ports the bridge may bind, the kernel holds the bridge and
  everything it starts to them, or the bridge ends with one line and exit 1**
  (2027-01-02). **Don't put a statement before that call, or an initialiser
  that writes, listens or starts anything (what runs before it runs twice, and
  isn't held the first time), let the bridge go on where the value can't be
  read, a call fails or the lock isn't proven, name the program by
  `/proc/self/exe` for its second execution, or leave the two names to what it
  starts.** `TestMainBeginsWithTheListenLock`,
  `TestABadListOfPortsStopsTheProgramBeforeItsSettings` and the tests of
  `internal/listenlock` pin it.

*Two rounds.* Landlock holds the thread that asks for it and whatever comes of
that thread, and a Go program has several threads before `main` begins. So the
first round locks its goroutine to its thread, has the kernel refuse that
thread every other TCP port, and executes the program once more from it, as the
same process. Every thread and every child of the second round comes of that
one thread. The second round finds `BRIDGE_TCP_LISTEN_LOCKED=1` beside the
ports, proves the lock, and takes both names out of its environment, so that
nothing it starts inherits them. `/proc/<pid>/environ` keeps what the second
execution was given, both names, for as long as the process lives: whoever
checks from outside reads them there. With neither name set, `Hold` looks for
the two and returns.

*The mark is not the lock.* It is a word in the environment, and a bridge that
believed it would go on unheld wherever somebody had written both names into a
service's settings. So the second round asks the kernel for port 0 of
127.0.0.1, which is any port at all, on a plain TCP socket and on an MPTCP one,
and goes on only with the answers that a held program gets. Every other error,
EMFILE for one, proves nothing and is no start. The proof shows that the
process is held, not that the ports are these and no others: whoever sets a
service's environment decides on its ports anyway.

*MPTCP.* Go's own listeners take an MPTCP socket where the kernel offers one.
Some kernels hold such a socket to Landlock's rule for TCP and others don't. On
those a bridge would bind past the lock, so it doesn't start before MPTCP is
off. `net.mptcp.enabled` belongs to the network namespace: a container with a
network of its own has a switch of its own.

*What the second execution must not lose.* The process id, every argument,
`argv[0]`, the environment (one entry of each of the two names), standard input
that nobody has read, every open descriptor, the limit on open files (Go raises
it as it starts, and `syscall.Exec` puts it back first) and the name in `ps`.
The kernel takes that name from the path it is given, so the bridge gives it
`argv[0]` where that is a path to the file it runs, and the file's own path
otherwise. `/proc/self/exe` would name every bridge `exe`. Started by a name
alone, found through PATH, where that name is a link to a file of another name,
the bridge is called after the file.

*What nothing the bridge starts can do any more.* A program without privileges
may take a Landlock rule only with no-new-privileges on, and that passes to
every child. So none of them gains a right through a set-user-ID bit or a
file's capabilities.

*A listener whose port isn't named* gets EACCES and does what it does for any
other bind that fails. The API and the console end serve with exit 1, which
`bindRefusalIsTheHosts` counts as the host's trouble (but where the backup
beside the program has file capabilities the program lacks), so a new version
isn't rolled back for it. The DLNA server, the player's surface on the network,
the track route for MPD and the console's home-network socket each leave serve
running and say so in their own words, and `bridge doctor` finds such a port
"not bindable". Nothing decides beforehand whether a listener is needed.

Files, connections out, UDP (HTTP/3 with it) and unix sockets are as they were.
The record is in
`ops/engineering-log/2027-01/2027-01-02-listen-ports--feat-listen-ports.md`.
