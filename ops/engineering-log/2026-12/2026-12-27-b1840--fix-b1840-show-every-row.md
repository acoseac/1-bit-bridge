## 2026-12-27 — B1840: the web player's Folders page and a key's page show every row

`GET /api/library/browse` answers 500 folders and 500 tracks at a time, each list with a cursor and a total of its own.
The web player asked for the first page alone. Only the player's scripts and one style rule change; the endpoint was
right and is as it was.

### On c896136a, which this builds on

- **The Folders page stopped at 500 folders and 500 tracks and said nothing of the rest.** A library whose root holds
  647 artist folders showed 500 of them.
- **A key's page gave the rows it had drawn as the key's count**: "500 tracks in A minor (8A)" for a key of 1,204.
- **In WebKit the Folders page lost the reader's place** at every redraw and every way back, and stood at its top. Its
  rows were `content-visibility: auto`, under which WebKit has no heights for them as they go in.

### Settled

- **Folders and tracks are two lists, each with its own Show more** and how many of how many it shows. So every folder
  stands before the first track, however far either list is opened. A key has the one list. Both pages draw through
  `renderBrowse`.
- **A request for more names one list.** The bridge goes by a cursor's presence, an empty one's too, and leaves out the
  list whose cursor is missing. Each list's requests have a key of their own, since both lists can be loading and
  `getJSON` ends an earlier request under the same key.
- **A cursor is a path and goes out through `encodeURIComponent`.** `safeQuery` keeps a plus as a plus, so a space that
  `URLSearchParams` writes as one would name another place in the list.
- **Show more stands only while the bridge gave a cursor and its total is larger than what is shown.** Exactly 500 rows
  come with a cursor that has nothing behind it, and a total can count a row that no page brings, since the bridge reads
  the rows and their total one after the other.
- **A list ends at an answer with no rows, and at one whose cursor is the one that was sent.** A file name that is no
  UTF-8 reaches the browser with other characters in it, and a cursor made of it can bring the same page for ever. That
  such a cursor can also repeat rows or pass over some is the bridge's, and stays.
- **How far a list was opened is kept in memory, for each list of each folder and of each key.** A draw asks for the
  first page and then for the rest of each opened list in one request, 2,000 rows at most, and draws once all have
  answered: `route()` restores the reader's place right after the draw, and their row has to be there by then. A list
  opened past 2,500 rows comes back with 2,500. Where the rest fails, the first 500 stand with their button.
- **An answer is used only while its page is shown and has not been drawn again** (`overtaken`). The page asks that
  before it uses its first answer, before it draws, and before it takes a further page's rows, words and depth. So a
  further page that is still loading while the page draws itself again is lost, and the reader presses again.
- **The rows lie in a `list-body`, as the paged lists' do.** There `player.css` has them laid out as they go in, and
  WebKit keeps the place.

### Left as it is

- The folder page's summary, which counts the whole subtree; the rows, the crumbs, the empty states and the error.
- After a page that is not a list's last, the focus stays on Show more, which the new rows have pushed further down.
- The words of a key's page without a key, and a comment in `app.js`, place the wheel on Smart Mixes. It is on Stats.

### Tests and controls

Thirteen tests, 27 cases with 96 checks, run the shipped modules over the list harness's page. Its bridge answers the
endpoint as the real one does, by a cursor's presence and with both totals on every page. It keeps each request as the
page wrote it, since a decoded query hides a space written as a plus. On c896136a's scripts twelve of them were red. The
thirteenth, `TestAListWithNothingMoreHasNoButton`, holds what the old page did right.

Twenty-nine controls, each one change of a committed script on a clean tree, ran over the 77 tests of the list harness.
Each was red in every case predicted for it:

- both lists' cursors in one request, the other list's sent empty, or an empty one in the first request:
  `TestAFolderShowsEveryRowOfItsLevel`, with the other tests that read what was asked for;
- a cursor through `URLSearchParams`: `TestAPathGoesOutWholeInEveryRequest`, with most cases past a first page;
- one request key for both lists: `TestAFoldersTwoListsLoadAtOnce` and the three redraws of two opened lists;
- the folders' new rows put at the page's end: `TestAFolderShowsEveryRowOfItsLevel` and four more;
- the guard out: all ten cases of `TestALateAnswerDrawsNothingOnAFoldersOrAKeysPage`; each of its five places alone, and
  the guard blind to a redraw or to an operator page: the cases of that kind, or, for a first page's failure,
  `TestALateFailurePaintsOnlyThePageThatAsked`;
- no depth kept: `TestEachListKeepsItsDepthAndTheReaderTheirPlace`, with every case that draws an opened list again; one
  depth for a page's two lists: that test alone; one for a folder and a key of the same name:
  `TestAFolderNamedLikeAKeyHasADepthOfItsOwn` alone;
- the key's count from the rows shown: `TestAKeyOfTheWheelShowsEveryTrackOfIt` alone;
- and eleven finer ones: the rows outside a `list-body`; a repeated cursor followed; Show more by the total alone or by
  the cursor alone; the focus taken from wherever it is, always given to the last row, or given to a track without a
  `tabindex`; the rest asked for without its bound, or its failure not caught; the button live while its rows load; and
  a failure left unsaid.

Three of them were also red in an older test that opens a key's page. One control found a gap: with the guard after the
first answer alone out, nothing was red at first, since the guard before the draw hid that the page had asked for more.
Two cases of an opened list's first page were added for it.

The pages were also looked at in headless Chromium 159 and WebKit 27.2, over the package's own server and a store with
one folder of 647 folders and 1,204 tracks, all in one key, in a desktop's window and a phone's. The rig is not
committed. With the tracks opened to 1,000 and the reader at about the 760th, the same track stood at the same place
after a redraw, after Back from another folder and after Back from Stats. After a list's last page its first new row had
the focus, and the page had not moved. Nothing ran sideways. With the rows outside a `list-body` WebKit stood at the top
each time, as it did on c896136a's page.

### Checks

On go1.27.5 and node v24.24.0, linux/amd64, with the release tags: `node --check` takes the three changed scripts,
`gofmt -l` lists nothing, and `go vet ./internal/admin` is clean for Linux and for Windows. `internal/admin` whole, its
1,516 listed tests in one process, passes under `-race`. `make docs-check` and cmd/bridge's sweeps over the tree pass.
`make test` and `make build-all` were not run, nothing was run on Windows or macOS, and no phone was used.
