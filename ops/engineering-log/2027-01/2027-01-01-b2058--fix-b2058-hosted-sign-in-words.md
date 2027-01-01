## 2027-01-01 — A hosted library's sign-in page says where to go (backlog B2058)

Somebody who signed up in the app and types their library's address on a computer met "Username / Password", which nobody
had given them. Their way in is the upload link the app sends, and no page said so.

### What changed

On a bridge with `deployment.managedControls` (`managedDeployment`):

- **The sign-in page** opens with "Open this library from the 1-bit app" and says how. The form is the same one with the
  same script, folded under "Operator sign-in". The script posts it without leaving the page, so a refused sign-in leaves
  the fold open and the error in view.
- **The notice after a link that did not redeem** says to send a new one from the app, or to ask the operator. It names both
  because links for such a bridge are made in a shell too.
- **The login link's own page** has another sentence. Its form, method, headers and failure codes are as they were.

"Managed" does not prove that a library is a 1-bit Cloud one, so the hint begins with "If". A stranger can now
tell that somebody runs this bridge for its owner, and nothing else that is new: not what is managed, whose account it is
or what the library holds. The pages already showed the library's name and the version, and the form the user name.

### Every other bridge

Both pages are the same bytes as before. `internal/admin/testdata/login/` holds what the code before this change served for
the form, the form after a stale link and the link's page, with a mark for the version. `deployment.managedSettings` alone
does not make a bridge a managed one, and is a case of that test.

The hosted pages are tested as that baseline with the listed words replaced and nothing else.

### How it was looked at

In a headless Chromium, at 375 and 1280 px, light and dark: nothing is cut and nothing scrolls sideways. With the keyboard
alone the first Tab lands on "Operator sign-in", Enter opens it, and after a wrong password the fold is open, the error is
drawn, and the accessibility tree has it as an alert.

### Left as it was

The page's script disables the submit button directly, and the console's rule is to go through `setDisabled`. That helper
is in `app.js`, which this page does not load, and the script is part of the self-hosted page's bytes.

The error still shows the answer's code, `invalid_credentials`, as it does on every bridge.
