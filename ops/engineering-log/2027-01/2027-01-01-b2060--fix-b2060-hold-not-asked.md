## 2027-01-01 — A library hold nobody asks for is no failure (backlog B2060)

A bridge with direct media on, the mirror and the hosted-tenant hold off, and a policy without a legacy cutoff never asks
the library hold for a new request: `Classify` answers it before the cutoff. Such a library has no `libraryhold.json`, and
both doctors called that a failure, and the log a warning, for as long as it ran.

### What changed

`Snapshot.HoldNotAsked` is the one rule, for the log and for both doctors. The hold is not asked where its reason is exactly
`missing`, the mirror and the hosted-tenant hold are off, and a policy is taken that has no legacy cutoff. Then the doctors
say "no library hold; with these settings new requests ask for none" and the log's line is at Info.

Everything else is as it was: a failure and a warning for a missing hold beside a cutoff, in force or still to come, where no
policy was taken, and with either switch on, and for a hold that is stale, malformed or untrusted beside any policy. So is a
newest policy that is not taken while the one in force has a cutoff. `Classify`, the guard and what the reader makes of the
files did not change.

### Three things that are easy to get wrong

- **The line speaks of new requests.** A body admitted under a cutoff keeps its epoch and asks the hold to its end, so it is
  cut when a later policy drops the cutoff and the hold is missing.
- **The log's level is part of what was already said.** A cutoff that arrives leaves the hold's state and reason as they were.
  Without the level in the key, the warning would never come.
- **`bridge doctor` reads afresh.** Its reader has no earlier version to compare with, so it can take a policy the running
  serve did not take. Its line says that it goes by the files as they are now and points to the console's Diagnostics page.
  The console's line is serve's own reading and has no such addition.

`Config.HoldByCutoffAlone` tells the reader about the two switches. Its zero value warns of every missing hold.

### Tests

`TestAHoldNotAskedDecidesNoNewRequest` asks the classifier itself: wherever the rule says that the hold is not asked, every
request on every surface is answered alike whatever the hold's state. With a cutoff in force, as the control, it is not.

The state directory's trust is checked on Linux alone, so the case that runs serve's start and `bridge doctor` over real
files (`TestServeAndBridgeDoctorSayWhetherAMissingHoldIsAsked`) runs there only.
