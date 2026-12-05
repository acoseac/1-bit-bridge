## 2026-12-05 — B1172: the doctor's load validates the bytes it is keyed by

### The defect and the fix

`loadDoctorConfig` read revision A, began the probes of A's roots and keyed its bounded load by
A's bytes (`doctorConfigKey`), and its worker loaded the path again (`config.Load`): a file
rewritten to B before the worker started was validated under A's key, and where B's root held
that validation, a console run after A was restored joined the work, failed config-file as a
load that had not finished and checked no topology. The doctor now reads once through
`config.ReadConfigBytes` (`readConfigFile`: the path, the cause, the advice for a link to no
file), answers a read error at once with no work begun, and loads those bytes in the worker
(`config.LoadBytes`, `loadData`); an empty file still reaches the decoder. The config-file hint
for an unfinished load names no read of the file, and the writer sweep counts the new reader.

### Reds and greens (Linux amd64, Go 1.27.3), each predicted in writing first

`TestConsoleDoctorLoadsRestoredConfigBytes` writes B at the clock read that admits the first
load's work, holds every validation of B's root, restores A, moves the clock past the first
work's bound and runs the console's runner with B's load still held; its topology stand-in
refuses A's ordered roots alone.

- Base (5cd81b2f): `restored A must load and report its topology`. The first load met B's root
  first: no roots, unfinished A's two, "the doctor's run was stopped before it loaded"; 2
  validations of B's root, both held at the console's run; config-file fail "<path>: its load
  still has not finished, 11s after the doctor began it"; nested-root-links absent.
- Fix (7ab9ea41): pass. The first load answered A's two roots in order, no error; 1 validation
  of B's root, held at the console's run; config-file ok, the path; nested-root-links fail "the
  stand-in refuses the restored roots".
- `TestDoctorConfigReadErrors`, base: the link to no file kept its path, advice and both causes
  but admitted a work (the runner's clock read twice after the run began); the empty file
  passed. Fix: both pass.
- `TestTheConfigWriterSweepReportsEveryShape`, base: "the sweep reported 45 problems, want 46",
  the in-turn `config.ReadConfigBytes` missing; fix: pass. `TestEveryConfigWriterTakesTheConfigLock`
  passes on the real tree at both.

### Controls: overlays of 7ab9ea41's doctor.go; each test green again without it, tree clean

- `config.LoadBytes(path, data)` to `config.Load(path)`, the key kept: red at the same line as
  base, the first load meeting B, 2 validations of B, config-file "still has not finished, 11s"
  and no topology row.
- `config.ReadConfigBytes(path)` to `os.ReadFile(path)`: the link case red on its refusal (a bare
  "no such file or directory"), its admission line and the empty case green.
- The early return widened to `err != nil || len(data) == 0`: the empty case red ("loaded as
  <nil>, [], <nil>"), the link case green.

### Gates

Pinned gofmt: clean. `go vet ./...`: clean natively and, with CGO_ENABLED=0, for linux/amd64,
linux/arm64, darwin/arm64 and windows/amd64. The two new tests at `-race -count=3`: green, and the
console case 3 of 3 with BRIDGE_LIBRARY_ROOTS and BRIDGE_DEPLOYMENT_MANAGED_CONTROLS=restart set.
`go test -count=1 -timeout 45m ./...`: 95 packages ok, 793 s (cmd/bridge 788 s). `go test -race
-count=1 -timeout 45m ./cmd/bridge ./internal/config ./internal/doctor`: ok, 1,970 s, 17 s, 11 s.
