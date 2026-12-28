## 2026-12-27 — B1867: Ctrl-C and a plain kill end the bridge at its menu and at init's questions

At the launcher menu and at a question of `bridge init`, Ctrl-C did nothing, and neither did `kill PID`. Now they end
the process there, with 130 and 143. The rule is in `.claude/rules/cli-serve.md`, its reasons in
`ops/History-rules-cli-serve.md`.

### On 0e939a3f, which this builds on

- **`main` registers both signals for every command**, since `scan`, `analyze`, `upscale` and others stop by its
  context. The menu and init wait in a read of stdin that knows nothing of that context. So a signal cancelled a context
  that nobody was looking at, and the question stood as before.
- **Enter, the way out that was left, took the question's default.** At init's last question the default starts the
  bridge.
- **On Windows a Ctrl-C can end the read by itself, with no input.** `ask` and `confirm` then took the default with no
  key pressed.
- **`menuLoop`'s comment said that Go's default handling ends the process there.** It does not, once `main` has
  registered.

### Settled

- **Each question registers the two signals for itself**, through `atPrompt` in `cmd/bridge/prompt.go`, before it prints
  and only while it is asked. A signal that came earlier, during init's work or to a bridge the menu ran, cannot end a
  later question. `main`'s registration stays as it was, since init must not end halfway through a certificate or its
  config.
- **A question that took a signal never answers.** Its caller would write a file or start a bridge while the exit is on
  its way. So `atPrompt` waits for its goroutine once the read has ended, and looks in its channel once more after
  `signal.Stop`.
- **On Windows it waits up to a second for the signal**, only at a terminal and only after a read that ended with an
  error and no input. A signal later than that finds the default taken, as before.
- **All six questions of the menu and all five of init go through it**, each printed and read together. Their texts,
  their defaults and their answers to an end of input are as they were.

### Left as it was

- A signal between two questions, while init works, still ends nothing: init goes on to its next question.
- The other commands' questions are not changed: `restore`, `cert rotate`, `reset-player`, `update`, `tsnet logout`,
  `manifest clear-missing`, the DSD test and the password question of `admin reset-password`.
- No test fails when a new question reads stdin by itself. The tests hold today's questions.

### Tests and controls

Four tests run the test binary as the bridge, on Linux and macOS, and send it a real signal once the question is on its
output: init at the library folder and at the display name, init over a config that is there, the menu, and the menu
after a bridge that it started and Ctrl-C stopped. On 0e939a3f's code, with the menu's state asked through a variable
for the tests, all four were red, each after 20 s with a process that went on waiting. The last was red in its second
half alone: that Ctrl-C stops the menu's bridge and the menu comes back held already.

Four more ask in the test's own process, on every platform, with stand-ins for the signals, the exit and the wait. The
menu's six questions, and the four functions init asks through, each register a channel before they print and give it
back before they return. And a signal is put at each point where `atPrompt` has to find it.

Eight controls, each one change to one file, were red where predicted:

- `atPrompt` registers nothing: the four tests with a real signal, and three of the four in the process;
- the registration alone does nothing: the four tests with a real signal and no other, since the four in the process
  have a registration of their own;
- no wait for the goroutine: `TestAQuestionThatTookASignalNeverAnswers` alone;
- no last look in the channel: `TestASignalAsTheQuestionGivesItsChannelBackEndsTheProcess` alone;
- no `signal.Stop`: `TestEveryQuestionIsAskedWithItsOwnSignals`, and the test of the last look, whose signal comes from
  the stand-in for `signal.Stop`;
- no wait on Windows, and a wait of zero there: `TestAQuestionWaitsForTheSignalThatEndedItsRead` alone, both times;
- the newline written to any stderr: `TestASignalEndsTheMenu` alone.

The bridge was also run in a real terminal on Linux: the menu, and init at the library folder, at the display name and
at its last question. Each time the exit code was 130 or 143 and the terminal was left on a new line. At the last
question the config was written, and no bridge was started. A build that registers nothing went on waiting at the menu
and at that question.

Not checked: Windows itself, where the wait of a second has not met a real console, and a run on macOS. `go vet` ran for
both here, and the tests were compiled for Windows.
