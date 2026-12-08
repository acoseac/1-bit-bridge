## 2026-12-08 — B1004 PR 3c: the resolver, `POST /v1/media-url` and `directMediaV1`

Branch `feat/b1004-pr3c-resolver`, from main `018597b2`; its brief was checked at `0b5009e8`, and no
file a premise cites moved between the two. Everything is off by default: with
`directMedia.resolverEnabled` off, every existing route answers as at the base, headers included
(3b's two byte-route goldens and its switch-off pins, untouched and green), and the new route answers
404 `direct_media_not_supported`. The rules are `.claude/rules/direct-media.md`'s, with the route's
bullet in `wire.md`; `PROTOCOL.md` gains the route's section after `/v1/download` and its rows.

### What landed

- **The classifier's resolver surface**, the one change to an interface PR 3b pinned, made under its
  brief's review: `SurfaceResolver`, `Request.SecondPass` and `Decision.Sign` (the signer answers this
  request). On the resolver's surface every step before the policy's is a byte route's; then no
  policy taken is the signer's on the first pass and refused on the second; a pending publication is
  the policy's list alone on the first pass, a fact too on the second; and past a rollback and a
  pending publication the request is the signer's, its cutoff and the policy's currency never asked,
  but the library hold refuses the eligible class as it refuses a byte route's. Before any production
  edit, `TestTheByteRoutesDecideAsTheyDidBeforeTheResolversSurface` captured the byte routes'
  decisions at the base: 24 requests (four kinds, three client versions, both intents) on both byte
  surfaces in 46 states, 2,208 decisions written out as literals; it passed at the base, in its own
  commit, and passes after.
- **The mint** (`internal/directmedia/mint.go`, beside the transport, whose file is untouched): §2.4's
  request, §2.5's answers decoded member by member (the policy decoder's `object`, so a repeated
  member, a value of another type and a second JSON value are refused), §2.6's checks named
  (`url_length`, `url_bytes`, `url_scheme`, `url_userinfo`, `url_fragment`, `url_port`, `url_host`,
  `url_syntax`, `expires_at`, `size`, `object_version`, `etag`) and §2.7's closed table.
- **The one resolver** (`internal/directmedia/resolve.go`) over the guard's state and its facts: the
  first pass; the signer asked only where it gives the request; a 200 followed by the second stat;
  facts recorded through the three calls PR 3b pinned; the second pass.
- **The route** (`internal/api/media_url.go`): the body, the variant, the routing table before any
  stat, the one resolution, a directory or what is not a file, a rendition's checks
  (`freshVariant`, now the one function `serveVariant` shares, its answers byte for byte the
  download's), then the resolver; every error carries `X-Onebit-Error-Code` in every setting
  (`errorCodes` marks `/v1/media-url` with or without a guard); `directMediaV1` between
  `diagnosticsSummary` and `dlnaArtwork`, the capacity 42.
- **The doctors' `direct-media-signer` line**, after the `direct-media` line, whose wording is as it was.

### Decisions and readings

- **`forbidden`** is never the route's: a signer's 403 other than `fair_use_refused` and a scoped
  `library_held` is §2.7's last row, 503 `media_unavailable`; the section says the word is the media
  host's, and that a bridge's routes for a mirrored library are a surface of their own.
- **`Retry-After`**: the 429's required and held to 1 to 3600 s, the 503's held to 1 to 60 s and left
  out where it is no base-10 integer, an HTTP-date included; zero or below is 1, above the bound,
  overflow included, the bound. A 429 with none, or with one that does not parse, is 503
  `media_unavailable` with no fact.
- **A `bridge` answer carries no lifetime** in v1, as the plan has it; the section says so.
- **The library hold before the signer**: the classifier's refusal is answered first, the signer asked
  nothing and no fact recorded. The same reading covers a hold the bridge cannot read or has not
  confirmed: an eligible original is then 503 `policy_unavailable` on the resolver too, the answer the
  byte route gives, rather than a signer call the byte routes would refuse.
- **The cutoff**: the resolver applies none, an unparseable `minClientVersion` included (every caller
  of the route is an app that knows `directMediaV1`); the rule that such a floor refuses on every
  surface stays the byte routes'.
- **A capability's URL is compared as written**: visible ASCII first, so a Kelvin sign is refused as a
  byte before any comparison of case; the host then compared lower-cased in ASCII, nothing in the
  authority decoded (`media%2Eexample` is another host). A signer's code is taken only where its header
  and its envelope name it alike. A path that is not UTF-8 is never sent (400 `invalid_path`), since
  JSON would send another name.
- **Where the signer's client is made**: once, at the API server's wiring from serve's boot config
  (`api.Server.WithDirectMedia`, which serve calls once with its guard), rather than in `cmd/bridge`:
  the handler-chain tests then build it from a config as serve does, and compile at the base. The
  console's doctor reads the same resolver (`api.Server.MediaResolver`).
- **The second stat** is taken after a 200 alone, before the 200's checks; an invalid 200 is 503 with no
  fact though the file moved; a second stat that fails or finds no regular file is 503 with no fact.

### Red first

Every new and touched test, black-box through `Server.Handler()` or a real start with the fake signer,
compiled at the base with only its production files restored, and failed there by its assertion: 29
of them, each first at the route's absence (`answered 404 404 page not found`), `directMediaV1`'s
absence, or a guard's new entry. Two passed there, as they must: the byte-route grid, and the
rate-class guard, whose new exemption is a list entry.

### Negative controls

Twelve, each an exact-once mutation of the commit in a worktree of its own, its red tests written
down before it ran, the whole `internal/directmedia` and `internal/api` packages and the three serve
tests run, then the file restored from git and the tree checked clean. Each turned exactly its
predicted tests red and nothing else:

| Mutation | Red |
|---|---|
| the host check dropped | `TestEachCheckOfADirectAnswerRefusesItAlone` |
| a bridge answer relayed without its fact | `TestTheSignersPublicationPendingIsRecordedAndClassifiedAgain` |
| the second classification skipped | that test and `TestTheSignersRollbackIsRecordedAndClassifiedAgain` |
| the path resolved a second time | `TestOneResolutionIsClassifiedAndSentAsTheFileItResolvedTo`, `TestASecondStatThatMovedIsRecordedAndClassifiedAgain` |
| the second stat taken after a 429 | `TestASecondStatThatMovedIsRecordedAndClassifiedAgain` |
| the routing step after the stat | six route tests, each with a routed track |
| the capability URL logged | `TestNoCapabilityURLReachesALogLine` |
| `directMediaV1` on `enabled` alone | two route tests and `TestTheResolverFollowsItsSwitchAtARealStart` |
| `directMediaV1` withheld under cannot-run | three route tests and `TestAStartWhoseSignerCannotRunFailsClosed` |
| the resolver's surface changing a console row | the grid and `TestTheClassifierDecidesEachRowInItsOrder` |
| a rendition answered without `Classify` | `TestAHostedRenditionIsJudgedByTheLibraryHoldFirst` |
| the moved stat's fact recorded for an invalid 200 | `TestASecondStatThatMovedIsRecordedAndClassifiedAgain` |

Writing the fifth's prediction showed a gap first: the fixture pins every file's mtime, so each
second-stat case moved the file to the same stat, and a fact a later case recorded wrongly would have
matched the one an earlier case recorded rightly. Each case now moves the file to a size of its own
and asserts that stat's fact (`d848d53e`, before any control ran).

### Size

Production: 646 lines of Go code added and 28 removed, blank lines and comments aside (the brief's
target about 500, its cap 700); tests: 1,540.

### Runs

The gates ran on this entry's commit; their results are in the PR's description, since an entry cannot
hold the runs made on the commit it is in.
