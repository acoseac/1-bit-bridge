---
paths:
  - "internal/directmedia/**"
  - "internal/config/directmedia*.go"
  - "cmd/bridge/serve_direct_media*.go"
  - "cmd/bridge/doctor_direct_media*.go"
---
# Direct media delivery: the tenant's state, the library hold and the signer's transport (`internal/directmedia`)

Backlog B1004, its plan `ops/plan-b1004-direct-media-bridge.md` (round 4, the accepted plan, cited by section). PR 3a (2026-11-28) adds the settings, the state reader with the library hold's snapshot, and the signer's transport; nothing on the wire reads them yet: the byte routes' classifier, counters and metrics socket are PR 3b's, the mint, `POST /v1/media-url` and `PROTOCOL.md` PR 3c's, the copy route B1's. The record is `ops/engineering-log/2026-11/2026-11-28-b1004-pr-3a--feat-b1004-pr3a-state.md`.

**The library hold** is always called that, never "hold" alone: the control plane has a maintenance hold of its own.

## The pinned interfaces

PR 3b, PR 3c and B1 consume these two; none of them changes either without a new review.

```go
// The fact interface: lock-free, one immutable snapshot a poll publishes whole.
type Facts interface {
	Snapshot() *Snapshot         // never nil
	HoldAdmits(epoch int64) bool // Snapshot().Hold.AdmitsAt(epoch, now) on the Reader's clock
}

type Snapshot struct {
	PolledAt  time.Time
	CannotRun []string // config.DirectMediaCannotRun(): no policy is current beside one
	Owners    []int    // root's, and signerUID's where it can run
	Marker    MarkerReading
	Policy    PolicyReading
	Hold      Hold
}

type MarkerReading struct {
	State   Migration // local, copying, verified, direct_enabled, or untrusted
	Reason  string    // "" where taken; missing (local); unreadable, not_json, schema_unknown, field_invalid (direct_enabled); writable, owner, link, state_dir (untrusted)
	Element string    // way, directory or marker, for a refusal of trust
	Since   time.Time
}
func (m MarkerReading) Migrated() bool // direct_enabled or untrusted

type PolicyReading struct {
	State   PolicyState // current, stale, none, invalid
	Reason  string
	Element string
	Taken   *Policy // the last policy taken in this process; nil for none or unopened
}
type Policy struct {
	Version             int64
	IssuedAt, ValidUntil time.Time
	InventoryGeneration int64
	DeliveryMode        DeliveryMode // direct, bridge
	LegacyCutoff        *Cutoff      // nil for none
	PublicationPending  []Representation
}
func (p *Policy) CurrentAt(now time.Time) bool

type Hold struct {
	State      HoldState // active, held, deleting, unknown
	Reason     string    // why unknown, or why the newest file was refused while the snapshot kept (version_regressed, left_deleting)
	Element    string
	Reasons    []string  // the hold's codes as written, known or not; non-empty exactly while held
	Epoch      int64
	Since      time.Time
	CheckedAt  time.Time // the last poll that confirmed it, on the Reader's clock; zero while unknown
	Generation uint64    // moves when State, Reasons, Epoch or Since change, never for a heartbeat
	Version    int64
	ValidUntil time.Time
}
const ConfirmBound = 5 * time.Second
func (h Hold) AdmitsAt(epoch int64, now time.Time) bool

// The signer's transport.
type Signer struct {
	Socket          string // directMedia.signerSocket
	UID             int    // directMedia.signerUID
	DialTimeout     time.Duration // zero: 1 s
	ExchangeTimeout time.Duration // zero: 5 s
}
func (s *Signer) Do(ctx context.Context, method, path string, body []byte, header http.Header) (*Answer, error)
func (s *Signer) Health(ctx context.Context) error
type Answer struct {
	Status                  int
	Body                    []byte // at most MaxAnswerBytes (16 KiB)
	Code, Scope, RetryAfter string // X-Onebit-Error-Code, X-Onebit-Error-Scope, Retry-After as sent
	Envelope                *Envelope // {"error","message"} for a status of 400 or more, where the body is one
}
type Error struct {
	Failure Failure // cannot_run, socket_missing, refused, closed_unread, peer_uid, deadline, too_large, malformed, unhealthy
	Status  int     // GET /v1/health's, for unhealthy
}
func PeerUID(c *net.UnixConn) (int, error) // SO_PEERCRED; off Linux, an error
```

## Rules

- **The direct-media and mirror settings are off by default, set through the environment alone (`BRIDGE_DIRECT_MEDIA_*`, `BRIDGE_MIRROR_ENABLED`), read once at serve's start from the boot snapshot, and fail closed: a variable that does not parse, white space alone included, sets its leaf's restrictive side (`enabled` and `mirror.enabled` on, `resolverEnabled` invalid, any other leaf unset), records its yaml path (`Config.envUnparsed`, which `Clone` copies, never its value) and stays in `envSet`, so a console save writes the file's own value; `DirectMediaCannotRun` is the shape check, hosted and mirror-only (the mirror needs `stateDir`, `signerSocket`, `signerUID` and `capabilityHost`, never `libraryRoot` or `metricsSocket`), and touches nothing on disk; `signerUID` is a `*int`, unset (root alone owns the state) told from 0; the four path leaves resolve in `resolvePaths`** (the plan's §4.9, §7.1). **Don't read such a variable as off or ignore it, log its value, let a save write the restrictive side, add a direct-media key to the settings PATCH, or refuse the config over one.** `TestADirectMediaVariableThatDoesNotParseFailsClosed`, `TestADirectMediaVariableThatDoesNotParseIsNeverSaved`, `TestTheDirectMediaShapeCheck`, `TestAMirrorOnlyEnvironmentLoadCanRun`, `TestTheDirectMediaLeavesAreEnvSettable`, `TestConfigCloneIsDeep` and `TestServeSaysWhichDirectMediaSettingCannotRun` pin it.
- **The state's trust is judged on the descriptors the reader reads through, never a path asked again: the way from the root opened an element at a time (`O_DIRECTORY|O_NOFOLLOW`), each element of the way neither the bridge's UID's nor writable by it, the state directory and each file owned by one of the owners (root, signerUID where it can run) and never by the bridge's UID, each refusing the bridge's writes as the kernel answers `faccessat2(W_OK, AT_EACCESS|AT_EMPTY_PATH)` on its own descriptor; link, then owner, then writable, the first met reported with its element; the files opened as files without following a link and never waited on (`O_NONBLOCK`); a root run untrusted (`writable` at the way), a host other than Linux and a `stateDir` that cannot run untrusted (`state_dir`); the tests set the bridge's UID and the way's root through `Trust` and make the fixture 0555 and 0444, so the real kernel check runs** (§4.4). **Don't fall back to mode bits, follow a link, ask a path twice, trust a root run, or skip the way above the directory in production.** `TestEachRefusalOfTrustIsReportedByItsReasonAndElement`, `TestTheOwnersAreRootAndTheSignerAlone` and `TestAStateDirectoryThatCannotRunIsUntrusted` pin it.
- **Marker first: a refusal of the way, the directory or the marker makes the state untrusted and leaves the policy unread; the policy is opened only where direct media is on and the marker reads direct_enabled (taken so, or present and not taken), and its own refusal never reaches the marker; a trusted local, copying or verified marker, or none in a trusted directory, leaves `policy.json` unopened (the round-4 rule), whatever the library hold says; the policy is read on the poll that first finds the marker direct_enabled** (§4.4, §4.6). **Don't open the policy beside a marker that does not read direct_enabled, read "no policy taken" as not migrated, or let the library hold change the marker's trust or open the policy.** `TestATrustedMarkerThatIsNotMigratedLeavesEveryPolicyUnopened`, `TestTheHoldIsReadBesideALocalMarkerAndOpensNoPolicy`, `TestTheMarkerIsReadFirstAndThePolicyOnEntryToDirectEnabled`, `TestARefusedPolicyBesideADirectEnabledMarkerLeavesTheMarkerTrusted` and `TestAMigratedMarkerWithNoPolicyTakenStaysMigrated` pin it.
- **Every member of the three files is required and decoded with a check that it is there, JSON's null never its absence or its zero (`inventoryGeneration: null` is `field_invalid`); the schema is read first (another is `schema_unknown`, so a restrictive member arrives only under a new schema); an integer is a number token of digits alone (never a string, a fraction or an exponent, at most 2^53 - 1); a time is RFC 3339 in UTC with `Z` and at most nine fractional digits; `validUntil` after `issuedAt` and within an hour of it, `issuedAt` no more than 30 s ahead of the bridge's clock; the policy's bounds as §4.3 counts them (7,000 entries, a path's raw token at most 1,024 bytes, escapes included, 8,239,327 bytes at every bound, 8 MiB read); a member the bridge does not know ignored** (§4.2, §4.3). **Don't decode a member with a plain unmarshal into its zero, measure a path's decoded string, or take a second JSON value after the object.** `TestEachPolicyThatIsNotTakenLeavesTheLastOneTaken`, `TestThePolicyAtEveryBoundIsTaken`, `TestAPolicyAStepPastABoundIsFieldInvalid`, `TestEachMarkerThatIsNotTakenReadsAsDirectEnabled` and `TestAHoldThatCannotBeTakenIsUnknown` pin it.
- **A policy taken stays in force until a later one is taken, whatever its age and whatever refuses after it, a replacement refused for its trust included: a lower version is `version_regressed`, the same version taken only where nothing but the times moved (`version_reused` otherwise); currency is the consumer's question at its own now (`Policy.CurrentAt`), beside the configuration's validity; where none was taken, `Taken` is nil** (§4.5, §4.6; round 5's item). **Don't drop the policy taken for a refusal, or call one current past its validUntil.** `TestATrustRefusedPolicyReplacementKeepsTheLastAcceptedPolicy` (on a live poll of the running watcher), `TestThePolicyGoesStaleByTheClock` and `TestAPolicyMemberTheBridgeDoesNotKnowIsIgnored` pin it.
- **The library hold (`libraryhold.json`: `schema` 1, `version`, `issuedAt`, `validUntil`, `libraryHold` with `state` active, held or deleting, `reasons`, `epoch` 1 to 2^53 - 1, `since`) is read at every poll whenever the reader runs (directMedia.enabled or mirror.enabled on), under the state directory's trust and the policy's decode rules; `reasons` are short codes (1 to 64 bytes of `[A-Za-z0-9._-]`, 16 at most, no repeat), an unknown one kept as text, non-empty exactly while held; a lower version is ignored (`version_regressed`, the snapshot kept and its confirmation left to age), a file never leaves deleting (`left_deleting`, the snapshot staying deleting), the same version is taken only for a heartbeat (`version_reused` otherwise), and whatever its version an epoch below the one taken (`epoch_regressed`) or a change of the state or the reasons at an unchanged epoch (`epoch_reused`) is refused; every other refusal, a missing file, an untrusted one, an unknown state (`state_unknown`) or schema, and a time at or past `validUntil` (`stale`) make the hold unknown at once, never active, its epoch, reasons and confirmation gone; the generation moves when the state, the reasons, the epoch or since change, and never for a rewrite of the times** (the library hold's contract). **Don't keep an active snapshot past a refusal, move the generation on a heartbeat or a poll that finds nothing new, read an unknown hold as active, or answer a byte or copy request of an unknown hold with the held message (503 `policy_unavailable`).** `TestAHeldLibraryIsReadAtOnePoll`, `TestAHoldThatCannotBeTakenIsUnknown`, `TestAnUntrustedHoldFileIsUnknownBesideATrustedMarker`, `TestALowerHoldVersionIsIgnored`, `TestTheHoldsGenerationMovesOnEachChangeAndOnlyOnAChange`, `TestAHoldNeverLeavesDeleting`, `TestAnEpochBelowOrReusedIsRefusedWhateverItsVersion` and `TestTheSameHoldVersionWithAnotherChangeIsReused` pin it.
- **The writer's rule (`Hold.AdmitsAt`, pinned): a body admitted at epoch E is written only while the snapshot says active at E and a poll confirmed it within `ConfirmBound` (5 s, two polls and a second) before now; a stopped watcher, a clock run back past the confirmation and a lower version left in the file each fail the check within the bound; a placement and a release between two polls leave the snapshot active at the new epoch, so a writer admitted at the old one stops; a heartbeat at the same epoch keeps it going.** **Don't let a writer check by its generation alone, or write past an unconfirmed snapshot.** `TestAPlacementAndAReleaseBetweenTwoPollsStopAWriterAtTheOldEpoch`, `TestAHeartbeatAtTheSameEpochKeepsTheWriterGoing` and `TestAStoppedWatcherFailsAWritersCheckWithinTheBound` pin it.
- **The watcher stats the files every `PollInterval` (2 s) on an injectable tick and clock, reads the marker and the library hold whole at every poll and the policy again only where its identity (device, inode, size, mtime, ctime) moved, publishes each poll whole behind an atomic pointer, logs each change of a file's state once by its state, reason and element, never a value, and survives a poll's panic (said once, by the runtime's own error alone, nothing published); serve starts it (`startDirectMedia`) from the boot snapshot only while directMedia.enabled or mirror.enabled is on, reads the state once before any listener accepts, runs it on serve's context, and joins it in the teardown before the store closes; with both off serve starts nothing and answers as before; the tests never sleep: a poll is called or a tick sent, and a bound is a watchdog alone.** **Don't poll on a timer of the test's, start the reader with both switches off, or let its stop outlive the store.** `TestServeReadsTheLibraryHoldOfACopyOnlyTenantBeforeItListens`, `TestServeWithDirectMediaOffStartsNoStateAndAnswersAsBefore` and `TestAStoppedWatcherFailsAWritersCheckWithinTheBound` pin it.
- **The signer's transport is HTTP/1.1 on its Unix socket, a connection of its own a request (no pool, no proxy, no HTTP/2), the peer's UID read by `SO_PEERCRED` (`PeerUID`) and compared with signerUID before a byte is sent, a mismatch closed and logged once per UID; the dial bounded at 1 s and the whole exchange, to the answer's last byte, at 5 s, the answer's head and body at 16 KiB each; every way no answer comes is a closed `Failure` whose text names nothing but itself (no path, body or error's words), and closed unread is exactly a connection that ended before a byte of an answer; a caller gone is its own context's error (a route's 499); an answer reaches its caller unchanged: the status, `X-Onebit-Error-Code`, `X-Onebit-Error-Scope` (the library hold's 403 `library_held` with scope `library`), `Retry-After` and the envelope; it carries no mint DTO (PR 3c's and B1's are built on `Do`); off Linux it cannot run.** **Don't reuse a connection, send before the peer check, relay an answer as read, or name the socket in an error's text.** `TestTheSignerTransportSendsOneRequestOnAConnectionOfItsOwn`, `TestEachSignerFailureIsItsClosedOutcome`, `TestACallerGoneIsItsOwnError`, `TestASignerAnswerIsHandedOnUnchanged`, `TestTheSignersHealthDecodes` and `TestTheSignerCannotRunOffLinux` pin it.
- **The fake signer (`directmediatest`) listens in the test's temporary directory bound by its basename from that directory (the test's working directory moved there, so the test is not parallel), answers what the test programs in turn, holds an answer on a channel the test closes and closes a connection unread, and records every request's bytes as they came; a client in the test dials its `Socket`.** **Don't bind it by a path past sun_path, or delay an answer with a sleep.**
- **Both doctors say one `direct-media` line, after the player's lines, from one function that states the state and claims no refusal (`directMediaCheck`): `bridge doctor`'s is a reading it takes now as its process sees it, by a reader that logs nothing (`doctorDirectMedia`), its summary opening "a reading taken now: "; the console's is the state serve's own reader published (`servingDirectMediaCheck`, over serve's boot config and `Reader.Snapshot()`, installed at serve's start whatever a reload does), opening "serve's reading: ", settings read now that differ from boot's adding that they take effect at the next start; where serve started no reader (both switches off at its start, a branch of its own) there is no line, or a warn that a switch the file turns on since takes effect at the next start. Each state is a case of its own and any other a fail: a fail for a setting that cannot run, an untrusted state (a root run's in its own words), a marker, a policy or a library hold in a state this bridge does not know, no policy taken, and a stale or unvouched one beside a migrated marker, and a library hold that cannot be read; a warn for a marker not taken, a newest policy not taken beside one in force, and a library held or being deleted; ok otherwise; each by settings and states, never a path or a value; no line while both switches are off.** **Don't say what a route refuses (nothing on the wire reads the state yet), read the console's line from the file as it is now, name the state directory's path, or ask the signer's health from a doctor run as another UID than the bridge's.** `TestTheDirectMediaLineStatesTheState`, `TestBothDoctorsCarryTheDirectMediaLine` and `TestTheConsolesLineSaysASwitchTurnedOnSinceTheStartWaitsForTheNext` pin it.
