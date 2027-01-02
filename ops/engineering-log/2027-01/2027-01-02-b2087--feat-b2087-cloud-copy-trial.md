## 2027-01-02 — B2087: a trial of the copy to 1-bit Cloud, from one real bridge to another

A bridge at home can copy its owner's music to their library in 1-bit Cloud, which is a bridge too (B2023). Every part of that
had tests of its own, each with a stand-in on the other side. Before the first release with it, two real programs ran against
each other over the whole way, with the faults of a real network and with real files. This change is tests and records, and no
production code. What is still open after it was reported apart, for orders of its own.

### The two bridges and the line between them

`cmd/bridge/cloud_copy_trial*_linux_test.go` builds the program of its own tree once and starts it twice, on loopback. Home is an
ordinary bridge, and the test presses its console's routes as the page does. Library takes music from other bridges
(`upload.receiver`), by a token that its own command made.

Home asks the account service at one fixed address, and goes by the proxy variables for it. So the test is its proxy. It answers
CONNECT for two names, the service's and the library's, and ends the TLS of both with certificates of an authority that Home's
process trusts through `SSL_CERT_FILE`. The service it plays itself, from the recorded answers. What is for the library goes on
over a connection of its own, whose certificate it checks. So it knows each request by its route, its place in a file and its
answer, and does to it what a bad line does: it cuts it after so many bytes, holds it or its answer, loses the answer, stands
still without an end, spoils a byte or a digest, and is slow.

- **Nothing leaves the machine.** Both processes have an environment made from nothing, an empty folder for `PATH`, and settings
  that switch off whatever a bridge asks or announces by itself. The proxy refuses any third name and writes it down. And every
  25 ms the test reads the sockets of both processes in `/proc`: one that leads off the loopback, asks for a name or is UDP ends
  the process and fails the trial. No run had either.
- **The folders are on a disk.** A bridge keeps its records on no tmpfs, which `/tmp` is on some machines. There the rig makes its
  folders under `/var/tmp`, and removes them at the end, also after a failure.

### The checker

It reads the disks of both bridges before and after a run and holds them against what Home says. It shares no code with the
feature, and asks neither bridge what it thinks of a file.

- A file that is called copied is in the library, under its path, with the SHA-256 that it had at home when it was compared. Where
  a trial changes files, the test keeps every version with its time.
- Of what the library had under a name of Home's, nothing was sent. Everything that it had is as it was, its times included, and
  nothing is there that Home did not send.
- Home's folders are as the trial left them.
- The numbers of the console add up, for the plan and for the copy.
- Library lists each song that arrived, with its title and its album, after the scan that it begins by itself.
- No secret, no id of a permission, no token and no folder is in an answer under `/api/cloud-copy/`, in a line of this feature's,
  or in one that a start without this feature does not print.

`TestTheTrialsCheckerGoesRed` spoils a good run in 18 ways, one at a time: a byte, a missing file, a file that nobody sent, an
outcome changed by hand, and so on. `TestTheTrialsSearchForSecretsGoesRed` and `TestTheTrialsWatchGoesRed` do the same for the
search and for the look at the sockets.

### What ran

The short form, `TestCloudCopyTrial`, is part of every run of the package's tests on Linux and takes half a minute. The long one,
`TestCloudCopyTrialLong`, runs with the test binary's flag `-cloudtrial=long` alone, and took 39 minutes as a whole. Its times here
are those of that run, which has four trials under way at once.

| Trial | How often | What came of it | Time |
|---|---|---|---|
| The whole way: a copy, a plan that finds nothing to send, a copy of what changed since | once in each run | nothing is called copied while the answer to its commit is held, twice; a song with other tags is named as another file and not written over; a song with a wrong digest is refused twice and is `damaged`; a piece with one wrong byte is refused and sent again | 7 to 9 s |
| A kill of either bridge or a cut line, at a moment that a seed picks | 120 seeds, and 6 in the short form | every song is copied, and no press is lost without a word | 85 s |
| A line that stands still, in the middle of a copy | 3 places | Home notices after 45 to 50 s, and everything is copied after a minute | 68 s |
| Pause, cancel, sign-out, and the end of the permission, by the service and by the library | 51: each at up to 11 places | each ends as it says; the next sign-in starts with no plan and no copy | 2 min |
| A library that gets full | once in each run | 100 of 130 songs are there, and the copy is paused and says so; with room again, it goes on after a press | 16 s |
| A library whose storage is slow | once | `received` for seven minutes and never `copied`, also after both were killed; then the 8 songs of which the storage had given its word, and in the end all 10 | 10 min |
| A file that changes, 8 ways, and a folder, 4 ways | 72: each at 6 moments | nothing is called copied that is not; a folder that went stops the plan or pauses the copy, by its name | 14 s |
| Names: accents both ways, case, dots, spaces, lengths, emoji, control characters, no UTF-8, `CON`, hidden ones, one album in two folders | once in each run | 11 of 25 are copied under their own names, and every other one has its reason | 7 s |
| Sizes: nothing, one byte, around one piece, around the most that the library takes | once | six are copied, in as many pieces as there should be; the empty one and the one that is too large are named | 7 s |
| One file of 5 GB, and Home killed past 4 GiB | once | copied, with nothing sent twice | 72 s |
| 50,000 songs in 5,000 folders, and Home killed in the plan and in the copy | once | all are copied, with nothing sent twice | 36 min |
| One file of 40 MB in pieces of 1 MiB, at 1 Mbit/s with 300 ms there and back and a cut every 20 s | once | it arrives, after 19 cuts | 6.7 min |

### What the numbers say

- **What is sent twice.** An interruption costs the piece that was under way: 1.7 MB of 126 MB in the 120 runs. 86 of them cost
  nothing, and none more than 64 KiB, which was one piece there.
- **Memory does not grow with a file.** With small songs Home had 46 MB and Library 52 MB, at most; with the one of 5 GB, 52 and
  56 MB. With 50,000 songs it was 157 and 65 MB. Those are the pages that are no file's, by a look every 25 ms.
- **50,000 songs.** Their plan takes 16 seconds, and its database has 91 MB, or 97 MB with the copy. The copy takes 34 minutes, 24
  songs a second. The console answered within 68 ms all the while, and was asked 17,800 times for each of its parts. After a kill
  the copy goes on within four seconds.
- **What stays after a press.** A pause keeps all there is, with its session at the library, and asks for nothing, also after a
  kill. After a cancel the library holds no session of the copy any more, except where the answer that named it never came. A
  sign-out, and an end of the permission once Home hears of it, leave no file of this feature at home. At the library a session
  that was under way stays for a day then, until it is swept: nobody has the token any more that could end it.

### Why the end of a session once did not come

`TestASessionThatACancelLeavesBehind` failed once on a Windows runner: "the end of the session did not come". Those words belong to
a wait that the test had until B2059. It read the library's sessions every 2 ms until there was none, and for that it opened a
session's `manifest.json` again and again while the library was removing it. Go opens a file on Windows without sharing its
removal, so a removal that meets such a read is refused. The library answers 500 then, the bridge asks once and never again, and
the session stays for the library's own sweep. The test held what it waited to see go. Since B2059 it waits for the bridge's
question and looks once after it, so there was nothing left to repair. The log of that one run was not at hand; it would show
the 500.

`TestEachStepOfTheLastWord` notes the nine steps from the cancel to the library's answer, each where it happens, and holds the
write that takes the session's record off the disk. `TestWhatKeepsACancelledSession` has the five ways in which the end does not
come at once because of the program: the disk does not let the record go, a sign-out comes first, the bridge dies between the
write and the question, the question is lost, or the library cannot remove the session. All five are meant. In the first the next
start asks. In the others nobody does, and the library sweeps.

### Breaks

Each was made alone in a copy of one file, through an overlay, with the tree as it is. The first two were built into the two
programs (`-cloudoverlay`).

| Break | What failed |
|---|---|
| the library takes a piece whatever its digest says | the whole way: the song with the wrong digest is `copied` |
| each file of a batch counts as copied before its commit is asked for | the whole way: 15 times "called copied before Library has said so" |
| a session's end is asked for before its record is off the disk | `TestEachStepOfTheLastWord` and `TestWhatKeepsACancelledSession` |
| a question for the end that failed is put again | two cases of `TestWhatKeepsACancelledSession` |

### What was rejected

- **A tunnel of encrypted bytes for a proxy.** It cannot tell a commit from a piece, and hits nothing that it is aimed at.
- **A package of its own for the rig.** It has one user, and goes by this package's own deadline for a wait.
- **A wait of so many seconds in place of a state.** Each wait is for something that the console or the line shows, and ends
  before the test binary does, so that both processes are always ended.
- **Random moments without the run's own count of requests.** Many strikes fell where nothing was under way. Each falls on a
  request of the run now, or up to 40 ms after it.

### What it does not show

The look at the sockets samples: one that opens and closes between two looks goes unseen. A kill is no power cut, since the
system keeps what a process had written. Both programs were on one Linux machine: no Windows, no macOS, no HTTP/3, no real
account service, no browser and no phone. The songs are made by the test, and small but for two.
