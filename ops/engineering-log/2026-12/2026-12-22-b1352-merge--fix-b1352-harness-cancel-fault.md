## 2026-12-22 — B1352 merged with main, and the gap it leaves

B1265 took qualification version 73 on main while this branch was open. The versions this branch's
earlier records call 73, 74, 75 and 76 are 74, 75, 76 and 77 since main was merged in;
`ops/b470-native-qualification.md` and `qualificationVersion` carry the new numbers.

### Left open: a fault recorded after the loop's last look

A handled `s` can still hide a fault. The lifecycle's loop checks a snapshot for faults, then selects on
the context, the change signal and the keys; a fault recorded between the two leaves both the context and
the signal ready, and the select may take the cancellation, which `withoutNativeCancellation` drops. The
race is older than this branch. Backlog B1577.

### Rejected: join the loop's words for every fault in the final snapshot

A clean stop would then exit 1. The stop refuses an admission (`errNativeRunEnded`) while the session's
context still runs, and `openFailed` records that refusal as a device fault, which reaches the final
snapshot. `engine.Fault` keeps a reason and a text, not the typed cause, so the snapshot cannot tell a
fault the stop caused from one the device caused. A fix needs that cause carried in the fault.
