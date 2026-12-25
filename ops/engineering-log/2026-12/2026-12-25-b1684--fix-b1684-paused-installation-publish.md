## 2026-12-25 — B1684: a paused installation's test waits for the reservation's report

`TestAPausedInstallationPublishesOnlyAReleaseItClears/none_to_clear` failed twice in CI, on #1698 (2026-12-21) and on
#1714 (2026-12-23). The first insert starts a reservation write on a goroutine of its own, and the owner publishes as it
handles that write's report (`reserveDone`), though nothing shown has changed. Held back until the test watches for a
publish, the report fails the case with CI's message; the installation itself publishes nothing. In `anothers_cleared` it
could pass for the installation's publish. The test now waits for "handled reservation" first. Under load 17 of 78,012
runs failed before and none of 78,012 after. Not proved: that both CI failures were this order; their logs were not read.
