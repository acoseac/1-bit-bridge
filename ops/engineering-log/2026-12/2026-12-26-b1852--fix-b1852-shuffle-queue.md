## 2026-12-26 — B1852 and B1853: a shuffled queue plays each of its tracks once, and an add at no track selects one

The queue of the console's web player (`static/player/audio.js`), while this browser is the output.

- **The order is drawn with the index that will be current**, which `reshuffle` now takes. `playQueueNow`,
  `take` and `restore` drew it while `state.index` was still the last queue's, or -1 in a fresh tab. So the track
  chosen stood somewhere in the middle, and what stood before it never played: an album of six, shuffled in a
  browser, played five of its tracks; pressed again, one; after a reload, two.
- **Once drawn it is edited.** `enqueue` and `removeAt` drew a new order, and tracks already heard played again.
  An added row now goes to a random place after the current one (`addToOrder`), and a removed row leaves the rest
  as it was (`removeFromOrder`). Where the row playing is removed, the order's next playable row follows it and,
  past the last of them, its first, stopped unless repeat is "all". Repeat "one" goes round nothing, so it stops.
- **Add to queue at no track selects the first of the added rows this browser can play**, stopped. The rows were
  added and none selected, so the bar stayed hidden and Play had nothing to play. The page hands its cover over
  with them, since an album's rows state none.
- **`letGo` is the one way to no track**: for a Stop, for an empty queue taken from the bridge's player and for
  the last playable row removed. The order, the cover and the count of failed tracks go with the queue; the next
  one would have met them. It also tells the lock screen: the load that lets the source go takes the `pause`
  event with it, and after a Stop the lock screen said "playing" over silence (seen in a browser).
- **`take` lets go at an empty queue**, where this browser's music went on under a bar that showed no track. The
  scenarios of a switch that waits for its answer pin that the music goes on until the answer comes, and in none
  of them was the queue empty.
- **A play in which nothing can play leaves the index as it was**, and the order is drawn with that one, which
  can lie past the new queue's end. A first form of this change drew no order there. A playlist's page keeps its
  Shuffle once its tracks have failed, and after such a play the tracks added next played in the list's order, or
  never.

### Settled from the code

- Every reader of the order (`peek`, `advanceNow`, `nextPlayableFrom` and now `removeAt`) looks the current track
  up in it and walks places from there. So each holds over an edited order, as long as it has every index of the
  queue, the rows this browser cannot play among them. A row that lands right after the current one changes what
  is next: `maybePrime`, which `enqueue` and `removeAt` call, lets go of what was warmed and, near the track's
  end, warms that row.
- Repeat "all" goes round the same order again, at a track's end, at Next and in what is warmed. As before.
- With the bridge's player chosen, the pages send an add to it and never call `enqueue`; nothing the console
  ships calls `removeAt`; and `take` runs only once this browser is the output. The stopped load touches nothing
  there.
- That load asks no gate, sends nothing and is no action of the reader's, so a switch to this browser that is
  outstanding still takes the bridge's queue.

### Tests and controls

Twelve scenarios of the bar's harness, 48 checks. Each that shuffles puts draws of its own in place of
`crypto.getRandomValues`, so that it asserts the whole order and the place each added row lands at: "each track
plays once" would pass over an add that always goes last. All twelve fail on the scripts of 6dbc8ba4, which this
builds on. The one for a play of nothing, `TestAnAddAfterAPlayOfNothingPlayableIsShuffledToo`, fails there by its
order alone, since each track played once: it holds the fault of the first form.

Each control was one change of the committed scripts, and each of the 28 was red where it should be:

- the index no longer handed to the draw: the queue played, taken and restored, and five more;
- the added row drawn over the whole order: `TestTracksAddedToAShuffledQueueLandAheadOfTheOnePlaying` and the play
  of nothing;
- the stopped load starting to play: the five scenarios of an add at no track, and
  `TestEveryStartOfThisBrowserAsksTheGate`;
- and 25 finer ones: another index at each place that draws, or no order at a play of nothing; a row lost from
  the order where the index lies past the queue's end; an added row always last, before the current one, or loaded
  while a track plays; a new order at an add or a removal; the list's successor for the order's; the order's end
  going on with repeat off, stopping under "all", or not told to the lock screen; an earlier or an unplayable row
  selected; the add counted as the reader's action; no order at that add, or no cover, in the player or from
  either page; the cover, the count of failures or the lock screen's word kept by a Stop; and an empty queue taken
  that leaves the element playing.

An order kept by a Stop turns none of them red, since the next add draws its own: nothing outside the player shows
it. The random sequences below read the player's state, and find it.

Neither of these is committed. The console was pressed in headless Chromium 159 on the old and the new scripts,
over the package's test server, with three albums of short tones, no player of the bridge's and no sound device.
On the new ones a shuffled album played each track once in a fresh tab, over the queue it had left, after a
reload and after a Stop. An add in a fresh tab showed the bar with its title and the page's cover, and nothing
sounded until Play. An add while a track played fired no event of the element, whose time kept step with the
clock. And random sequences of plays, adds, removals, ends, failures, Stops and takes ran through both scripts
under node. With shuffle off nothing differed in 3,536 steps of 136 sequences; left out were an add that selects,
a take of no track and, from no track to the next play, the cover and the lock screen's word. With shuffle on 90
of 136 went wrong in the old script and none in the new, nor any of 136 that mix it all.

### Checks

On go1.27.5 and node v24.24.0, linux/amd64, with the release tags: `gofmt -l` lists nothing, `go vet
./internal/admin` is clean and `make docs-check` passes. `internal/admin` whole, each of its 1,446 listed tests
once, in four shards of one binary without `-race`: 1,445 pass, and one skips for want of a volume that folds
letter case. `make test` and `make build-all` were not run, nothing was run on Windows or macOS, and no browser
engine but Chromium's was tried.
