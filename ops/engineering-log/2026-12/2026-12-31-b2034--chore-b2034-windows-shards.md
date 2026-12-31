## 2026-12-31 — CI: the Windows tests run as five legs, the race suite's backup in two (backlog B2034)

- **Why.** `test (windows-latest)` was the gate's slowest job, 41.0 minutes in run 52930840369, because
  `internal/admin` (1,459 s) and `cmd/bridge` (1,307 s) each run nearly all their tests one after
  another inside one binary. The race suite's `rest` came next, 28.2 minutes, 1,486 s of them
  `internal/backup`.
- **What.** `.github/scripts/test-shard.sh` takes the suite from `SHARD_SUITE` (`race`, the default, or
  `windows`), each with its own flags, groups and matrix key (`group:`, `wingroup:`). Windows: admin and
  bridge in two legs each and `rest`; race: `internal/backup` in two legs of its own. macOS stays one leg.
- **The risk is a test that runs in no leg.** Every leg checks its suite's whole matrix, counting only
  lines that open a leg, so a commented-out one is missing (it was counted before). A `go list` or a
  filter that breaks off half-way fails the leg: `go list ./...` was read from a process substitution,
  which drops its exit status. A leg's names go to `go test -run` in as many runs as Windows' command
  line needs (32,767 characters), and the runs together have to hold exactly the leg's names.
- **Checked** with a stand-in for `go` that lists the tree's names and records every `-run`: for each
  sharded package of both suites the legs together run its names, each once (admin 1,698, bridge 2,250,
  manifest 1,751, backup 374). A commented-out leg, a listing that breaks off and a failing run each
  fail the leg.
- **Kept:** Go's test cache. A cached result is one that the same binary gave with the same arguments,
  environment and files.
- The census of build and test commands (`scripts/third-party-licenses/tags.go`) knows the script's
  three commands and both suites' flags.
