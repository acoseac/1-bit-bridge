## 2026-12-31 — B2023, the sending bridge: a sign-in to 1-bit Cloud

A bridge at home is to copy its owner's music to their library in 1-bit Cloud. For that it needs a permission from the
account, and this is the part that gets one and gives it back: `internal/cloudcopy`, the switch `cloudCopy.enabled` (off
by default) and three routes of the console. The bridge asks the account service for a grant, shows a code, its owner
approves the code in the signed-in app, and the bridge fetches a token that can only add music. Nothing is copied yet,
and no page shows any of it.

The hazard was twofold. The token must reach no log, no answer, no backup and no other host. And whoever presses "Sign
out" has to be able to trust that the permission is over, or be told plainly that it is not.

### How the order was found

The bridge can stop between any two steps, and the service can take a request whose answer never arrives. So each step is
on the disk before the next one acts, and the file (`cloud-copy.json`) is the only copy of the secret that ends the
permission. What follows from that:

- **The token is saved, folder included, before it is acknowledged.** `atomicwrite` reports a rename whose folder sync
  failed as `ErrLanded`. Taken for a success, a power cut could leave a confirmed permission whose token nobody has. After
  a restart the file is written once more first, since it may be the one whose sync failed.
- **A token without its 204 is acknowledged again, and never fetched again after an outage.** The service may have taken
  the first `ack`. From then on it answers a `redeem` with 410, although the permission stands, and a bridge that asked
  that way would throw away a good sign-in.
- **A 410 does not free the place.** One `revoke` has to be answered with 204 or 410 first, so that no permission is left
  in the account that this bridge knows nothing of.
- **A sign-out goes on to `revoke` though its own write failed.** A full disk would otherwise keep the permission alive.
  The answer says that the sign-out is not on the disk, and the write is tried again.

### What was rejected

- **Ending a sign-in by this bridge's clock**, at the code's `expiresAt` or after the ten minutes the service gives a
  token. An approval in the last second still gives ten more minutes, and a small computer's clock can be wrong. Only the
  service's 410 ends one.
- **Taking every 410 for the end.** A proxy or a captive portal can answer one. It counts with the service's own code,
  `over`; any other is waited out like a failure.
- **Passing over a key the file has and this release does not know.** The next write would drop what a newer release put
  there. Such a file is said, left as it is, and turns this feature alone off.
- **Running without the data directory's lock**, as serve itself does where the lock cannot be taken. Two processes would
  undo each other's sign-out. The feature is off there and says why.
- **Answering the status on the home-network socket.** That socket asks for no password, and the status shows the code:
  a visitor could approve it in an account of their own, and the owner's music would later go there. All three routes
  are refused on it.
- **A setting for the service's address.** Whoever can change a setting could have the secret sent to a host of theirs.
- **Connections kept open between requests.** They are seconds or minutes apart, and one that died with a change of the
  network fails the request that takes it.

### What the code needed for it

- A named pipe in the file's place held up serve's start for good: opening one waits for a writer. The file is read
  through `fsutil.ReadAsFile`, which refuses it at once.
- `config.Edit` and the DAC's bind write a config that was loaded with their shell's variables over it, so
  `BRIDGE_CLOUD_COPY_ENABLED` would have ended up in `bridge.yaml`, which a release from before the key refuses.
  `KeepFiledSwitches` keeps this leaf too.
- A write that hangs past the stop's five seconds keeps the data directory's lock (`dataDirHold`), as the player's does.

### How it was checked

The tests answer from `testdata/grant-answers.json`, 20 answers recorded from the service's own handlers, over TLS. They
stop the bridge at every boundary, start it again from the same file, and compare every request and every write in order.
No test asks the real service.

One test puts both secrets into the file and searches everything around it for them: a real `bridge backup`, the rest of
the data directory, the log, its three downloads (the bug report bundle is one), what serve prints, and the console's
diagnostics, doctor, settings, counters and sign-in status. It does so signed in and while a save fails. The same
searches also look for what has to be there, so one that finds nothing at all fails.

Each break below was made alone, on a copy built in through `go test -overlay`, and its test failed:

| Break | Test |
|---|---|
| acknowledge though the save failed | `TestNoAckBeforeItsTokenIsOnTheDisk` |
| a failed folder sync taken for a save | `TestNoAckBeforeItsTokenIsOnTheDisk` |
| no new save after a restart | `TestNoAckBeforeItsTokenIsOnTheDisk`, in its case of a restart |
| fetch the token again after a lost 204 | `TestALostConfirmationIsAskedForUntilItComes` |
| forget on a failed `revoke` | `TestARevokeThatFailsForgetsNothing` |
| a 410 frees the place without a `revoke` | `TestTheServiceSaysThatItIsOver` |
| an answer from before the sign-out counts | `TestALateAnswerChangesNothing` |
| the code shown before it is saved | `TestACodeIsShownOnceItIsSaved` |
| follow a redirect | `TestNoRedirectIsFollowed`, for each of the five kinds |
| the secret in a failure's cause | `TestAFailureIsOneWordForTheLog` and `TestTheLogNamesNoSecret` |
| the file quoted by its own error | `TestServeStartsBesideASignInItCannotRead` |
| the secret in a line of the log | `TestNoSecretOfTheCloudSignInLeavesItsFile` |
| a snapshot takes the file along | `TestNoSecretOfTheCloudSignInLeavesItsFile` |
| the home-network socket let in | `TestTheHomeNetworkIsOfferedNoCloudSignIn`, and `TestTheHomeNetworkSocketSaysNothingOfTheCloudSignIn` through serve |
| run without the data directory's lock | `TestServeWithoutItsLockKeepsTheCloudSignInOff` |
| run on a demo bridge | `TestServeOffersTheCloudSignInOnlyWhereItsSwitchIsOn` |
| the lock let go at the stop | `TestACloudCopyWriteThatOutlivesTheStopKeepsTheLock` |
| a shell's variable saved into `bridge.yaml` | `TestACLIWritersSaveKeepsTheFilesOwnCloudCopySwitch` |

### Left open

- Where the sign-out never reaches the disk and the bridge stops before a later try, the next start finds the old
  sign-in. The answer to the press said so. With nothing to send yet, the bridge finds out only when it is signed out
  again. The part that sends music has to end the sign-in when the library itself refuses the token.
- Windows has no way to sync a folder. A power cut there can bring an older state of the file back, and README says so.
- A lost answer to the first request leaves a grant that nobody knows. It runs out by itself.
