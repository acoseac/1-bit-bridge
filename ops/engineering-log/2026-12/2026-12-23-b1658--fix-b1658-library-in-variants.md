## 2026-12-23 — B1658: no clean-up of the renditions while a library folder overlaps their directory

On main, over a library root inside the variants directory with two aged originals, one named as a
rendition is, a tick of the background sweep unlinked both, and `--gc` of `bridge upscale`, `optimize`
and `render` each unlinked that one and exited 0. The rule, its reasons and its residuals are in
`ops/History-rules-jobs.md`; what the work settled besides:

- **The exception asks two things.** That the tree lies in the data directory is not enough: with a
  root inside the data directory and the default tree a link into that root, the sweep unlinked the
  root's originals. The data directory has to lie in the root as well.
- **`--gc` refuses a changed directory, by its identity, before it asks the second question**, so a
  link led elsewhere just before the unlinks never reaches it. One led elsewhere for the walk alone
  does, the order `TestAGCAsksTheLateOverlapQuestionOfTheTreeItWalked` takes.

Eighteen controls failed the cases predicted for them: each question removed, the first moved down,
the second asked of the configured path alone, each half of the containment removed and its exception
too, a path that does not resolve read as outside, a caller with no layout. Paths compared with their
links unresolved fail the root configured through a link and no other: a default tree that links into
a root is still refused by the second question, whose walked directory is resolved already.
