## 2026-12-30 — B1791b: which address a console login is counted under behind a proxy

With `deployment.adminTLSTerminatedByProxy` on, the console takes the client's address from the proxy's `X-Real-IP` and
`X-Forwarded-For`, counts failed logins under it and names it in its login lines. It now takes that address only where
the two headers agree, or where one of them alone names one. Where they name two addresses it takes neither: the login
is counted under one fixed word, `conflicting-proxy-headers`, which all such logins to a username share, and the line
gives that word as `ip`. With the setting off nothing changes. The rule is the login lines' bullet in
`.claude/rules/auth-tls.md`, the reasons are in the comment of `ExtractClientIP` (`internal/adminauth/clientip.go`),
and `docs/deployment/public-vps.md` says what a proxy has to send.

### Settled

- **No order between the two headers.** Caddy as it comes sets `X-Forwarded-For`, many an nginx `X-Real-IP` alone, and
  either order is right behind one of them and wrong behind the other. The bridge cannot see which it has. Its operator
  can, and can always make the headers agree or send one alone, so there is no new setting.
- **A fixed word, and not the connection's address.** Behind a proxy that address is the proxy's own, and `ip` in the
  line is what an operator's fail2ban acts on.
- **Every line of `X-Real-IP` is read,** as every line of `X-Forwarded-For` was. Two lines with two addresses disagree
  by themselves, and a line that is no address is passed over. `X-Forwarded-For` still gives its right-most valid
  address.
- **The comparison is of canonical forms,** so one address in two spellings agrees with itself.
- **The shared count is the limiter's as any other is.** Its number, its window and its delay stay, and a good login
  whose headers name two addresses clears it, as every good login clears the count it is under. One whose headers agree
  leaves it as it is.

### Left as it is

- Behind two proxies in a row, one header can name the client and the other the first proxy. The headers then differ
  for everybody, and all logins to a username share one count and its delay. A login link and a session that is already
  open are not counted.
- The API's pairing limiter and the metrics page's look at the headers have rules of their own.

### Tests

Eight new tests with 24 cases, 12 of them red before the change. The other 12 hold what stays: the headers agree, one of
them names no address, or the setting is off. `internal/adminauth` has
`TestExtractClientIPTakesNeitherAddressWhereTheHeadersNameTwo`, which replaces the test of the old order,
`TestExtractClientIPTakesTheOneAddressBothHeadersName`, `TestExtractClientIPReadsEveryXRealIPLine`,
`TestExtractClientIPPassesOverAHeaderThatNamesNoAddress` and `TestExtractClientIPReadsNoHeaderWithTheSwitchOff`.
`internal/admin` has three through the real login and the real limiter:
`TestLoginsWhoseProxyHeadersNameTwoAddressesShareOneCount`, `TestAGoodLoginGivesBackTheCountItIsCountedUnder` and
`TestAConsoleLoginWhoseProxyHeadersNameTwoAddressesLogsNeither`. No other test changed but in its comments.

### Controls

Twelve, each one change to the code as committed, given to `go test` as an overlay, so the tree was never written. The
red cases were written down by name first, and red were exactly those:

- `X-Real-IP` before the other header: 11 cases; `X-Forwarded-For` before it: 10;
- `X-Real-IP` compared in its own spelling: 3; `X-Forwarded-For` in its own: 2;
- only `X-Real-IP`'s first line read: 3; only its first valid one where there is an `X-Forwarded-For`: 1;
- the connection's address in place of the fixed word: 11;
- the fixed word also where the headers agree: 7;
- a good login that keeps the shared count: 1;
- the setting not asked: 4, an older test among them;
- a disagreement seen in an `X-Real-IP` that is no address: 5, two older tests among them; in such an
  `X-Forwarded-For`: 2.

### Checks

On go1.27.5, linux/amd64, with the release tags and `-race`, each test once: `internal/adminauth` (161 tests) and
`internal/admin` (1,696; one skips, for want of a volume that folds case), the second in eight processes, since one no
longer ends in time on four cores. The three new console tests and all of `ExtractClientIP`'s ran twenty times over. No
failure and no race. gofmt, `go vet ./...`, `go vet` of `internal` and `cmd` for Windows and `make docs-check` are clean.

### Not verified

No real proxy stood in front of a console, and what Caddy and nginx send by themselves was not measured. Nothing was run
on Windows or macOS. `make test`, which is the whole suite, was not run.
