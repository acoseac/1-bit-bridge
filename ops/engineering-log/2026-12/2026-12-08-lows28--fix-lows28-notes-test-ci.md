## 2026-12-08 — LOWS28: B1240's and B1251's Lows, and the Windows runner's CPU

Branch `fix/lows28-notes-test-ci` from main e6f56961 (local `main`: no remote here); no production line changed. Round 1
ran on Linux amd64, Go 1.27.3, the release tags, TMPDIR on disk, no `BRIDGE_` or `CMDBRIDGE_TEST_` variable inherited.

`TestServeTLSPathEnvironment` asked only that no `pair/` stood beside the config, while its decoy rows name
`$dir/decoy.crt` and `$dir/decoy.key`: each row now requires the config's directory to list `Music` and `bridge.yaml`
alone, after the check and after serve. K1, overlays on 80d71089, predicted in writing: `serveConfigRefusal` first
writing an empty `stray` beside its path failed all 13 leaves, after the check and after serve, naming `stray` (the
linked rows through their link); the same write in `runServe` just before that call failed all 13 after serve alone.
With main's test overlaid, both passed all 13; with no overlay, all 13 pass.

The B1251 intros (`backup.md`, `History-rules-cli-serve.md`) now say `cli-serve.md` keeps its other backup and restore
entries, the shared data-dir and config lock-order rules among them: a moved entry binds `bridge doctor` and serve's
start. The Windows runner's processor step in `gate.yml` (backlog B1182, whose two crashes golang/go#81238 likely
explains: exception recovery on windows/amd64 corrupting the Go heap; its report names AMX) reached main in 1ef5a1c0
(#1654), so this PR no longer changes `gate.yml`.

On 86d09112, this entry's parent, the census and qualification tests (`-count=1`), `-race -count=3` (three passes for
each of the 13 TLS and six settings-check leaves, 57, no skip or fail), the four source guards, `make docs-check`,
both test compiles, the YAML and `git diff --check` passed; `make fmt vet test build-all` on the final head is the PR's.

### Round 4

On 4c407971, round 3's head: 808d8ca8 (README, `docs/docker.md`), then this section. The README and `docs/docker.md`
changes left this PR by 808d8ca8: both files are as on main, so this PR no longer changes either.
What stays: the TLS path test's directory check and the B1251 intros.

On 808d8ca8, before this section, on Go 1.27.5, `make docs-check`, the cited-name guard (`-count=1`), the census tests
(`-count=1`) and `git diff --check` passed. No Go file changed. After this section's commit, e571c368, main
2e5d321d was merged in as d270c8fb.

### Rounds 5 to 9

On d270c8fb: the Round 2 and Round 3 sections and a paragraph of round 1 were removed from this entry, as the change
they described had left the PR by 808d8ca8, and the B1182 sentence says where its step reached main; rounds 6 to 9
corrected the intro, Round 4's wording and this section's wording and checks. On round 9's tree, on macOS,
`make docs-check` (Python only) and `git diff --check 2e5d321d` (the PR's whole diff against main) passed. No Go file
changed.
