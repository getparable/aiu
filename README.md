# AIU

Rate limits and reset times for **Claude** (Pro/Max), **ChatGPT/Codex**, and **Google Antigravity (`agy`)** accounts in one place — as a CLI and a Liquid Glass Mac app with an optional menu bar icon on macOS 26.

- Live 5-hour and weekly windows per Claude and Codex account, straight from the endpoints `/usage` and `/status` use.
- **ToS-safe Antigravity (`agy`) tracking:** reads quota snapshots via Antigravity CLI's official `statusLine` hook (`aiu add --agy`), and supports multiple Antigravity accounts via isolated `agy` CLI profiles (`aiu login --agy`). AIU never stores Google OAuth tokens, calls undocumented Google endpoints, or switches your primary Antigravity account.
- Keeps its own copy of each Claude and Codex account's login, so signing Claude Code or Codex into another account never loses one.
- `aiu switch` points Claude Code or Codex's saved login at any tracked account. Running Claude Code sessions follow within about 30 seconds. AIU restarts a running Codex daemon so connected terminals can reconnect with the selected account.

> **Unofficial, and read this before signing in with a Claude subscription.** AIU is not affiliated with, endorsed by, or supported by Anthropic or OpenAI. It uses internal, undocumented endpoints and the same OAuth clients as Claude Code and the Codex CLI; either company can change or block that at any time.
>
> Anthropic's rule is explicit. Its Claude Code [legal and compliance](https://code.claude.com/docs/en/legal-and-compliance) page says OAuth sign-in is "designed to support ordinary use of Claude Code and other native Anthropic applications", that developers "may not collect, store, or intermediate Claude.ai credentials or session tokens", and that Anthropic enforces this "without prior notice". AIU stores your Claude tokens and switches between them, which is inside that rule, not at its edge. Using AIU with a Claude subscription is therefore a choice you make against that rule, with your own account. OpenAI has published no equivalent rule for Codex sign-in; its terms draw the line at circumventing usage limits, which is a question of how you use `switch`, not of signing in.

## Install

Windows and Linux standalone CLI downloads, storage behavior, and the manual smoke
checklist are documented in [Platform support](docs/platform-support.md).

```sh
brew install getparable/tap/aiu
```

Then put the menu bar app where macOS looks for apps, so Launch at Login and Spotlight
find it. That path stays valid across upgrades, so the link survives `brew upgrade aiu`:

```sh
ln -sfn "$(brew --prefix aiu)/AIU.app" ~/Applications/AIU.app
open ~/Applications/AIU.app
```

On Apple Silicon this pours a prebuilt bottle in a couple of seconds — no compiler and
no Xcode. An Intel Mac has no bottle and builds from source instead, which is what the
Xcode requirement below is for.

Either way the app is built or packaged outside a browser download, so it carries no
quarantine flag and Gatekeeper never asks. Builds use a Developer ID signature when
the builder has one, or an ad-hoc signature otherwise. The latter makes macOS ask
again for Keychain access after each upgrade because the executable's code hash changes.
The first signed upgrade may need one last approval for items created by an ad-hoc build.
Before upgrading from an older AIU version, quit its menu bar app. Open the new app
after installation so both the app and CLI use the same credential store.

From a clone instead:

```sh
make install        # builds AIU.app into ~/Applications and links ~/.local/bin/aiu
```

A downloaded `AIU.app` carries the CLI inside it; **Settings → Terminal command → Install**
adds the `~/.local/bin/aiu` shortcut (same as `aiu link install`).

macOS 26 is required either way: the app targets it, and the bottle is built against it.
Building from source additionally needs Go 1.27+ and Xcode 27 — the panel needs the
Swift 6.4 toolchain, so Xcode 26 is not enough — and pouring the bottle needs neither.

Launching AIU opens its Settings window. Usage stays in the menu bar panel.
Settings → Show Dock icon controls whether AIU appears in the Dock; the menu bar
icon remains available when the Dock icon is hidden.

## Use

```sh
aiu add                        # track the account Claude Code is signed in to
aiu add --codex                # track the account Codex is signed in to
aiu add --agy                  # enable Antigravity CLI's official statusLine hook (read-only)
aiu login --agy [--label NAME] # sign in to another Antigravity account in an isolated agy profile (read-only)
aiu login --label work         # browser sign-in for another Claude account
aiu login --codex              # …or another ChatGPT account
aiu                            # all accounts, all windows, reset times
aiu --agy                      # Antigravity accounts only
aiu watch                      # live view
aiu switch work                # point Claude Code at a tracked account
aiu switch codex:alt           # same for Codex
aiu list | remove <name> | sync | whoami
aiu update                     # is there a newer release?
aiu --json                     # for scripts and status bars
```

For a second account, sign in from a private browser window so the sign-in page does not reuse the account your browser is already logged in to.

If Antigravity CLI already has a custom `statusLine` command, `aiu add --agy` never rewrites it. Instead it runs that command once with a synthetic probe payload (`AIU_AGY_PROBE=1` set) to verify it forwards stdin to `aiu hook agy`; if it does, AIU records an attestation for that command and enables tracking without touching Antigravity's settings. Re-run `aiu add --agy` after editing a custom script.

If an account's stored tokens expire or fall out of sync, choose **Relink with Browser**
from its `…` menu in the Mac app. Expired accounts also show a relink button on the
card. Authorize using that account's current browser session; Copy Link lets you
use a private window if your browser opens another account. AIU replaces the stored
credentials, keeps the label, and refreshes usage. Signing in to a different email
or organization fails without changing the tracked accounts. From the terminal,
use `aiu login claude:work` or `aiu login codex:work` to relink a tracked label.

Switch with `aiu switch codex:alt` or the Mac app. After saving the selected login,
AIU checks `codex app-server daemon version` and restarts a running daemon with
`codex app-server daemon restart`. All terminals attached to that daemon reconnect
and reload their saved conversations; turns that were running are interrupted and
their unfinished work is lost. If active turns keep the daemon from stopping within
about 10 seconds, AIU restarts it a second time, which makes Codex stop those turns
and start a replacement.
AIU confirms that a new daemon process replaced the old one. Selecting the already
saved account does not restart it, unless an earlier switch's restart did not
complete and the same daemon is still running. A restart that has started keeps
running if you press Ctrl-C, because stopping it midway leaves Codex refusing new
sessions; press Ctrl-C again to exit aiu while the restart completes. AIU does not start a stopped daemon or terminate standalone Codex
processes. The Codex desktop app and `codex exec` run their own app servers and
keep the previous account until they restart.

Standalone sessions (`--no-daemon`) and older Codex versions still need a manual
restart. Exit with `/exit`, then run this from the same project directory:

```sh
codex resume --last --no-daemon
```

`--no-daemon` starts a fresh process that reads the selected login instead of
reusing a shared Codex daemon's cached account. If your Codex version does not
support that flag, use `codex resume --last`. Use `codex resume <SESSION_ID>` in
place of `--last` to choose a specific conversation. If the daemon restart fails,
AIU keeps the saved login and reports a warning with the manual restart command.
Until a restart completes, new Codex sessions can fail with "Server is draining";
running `codex app-server daemon restart` again forces the stuck daemon to stop.
AIU records each daemon step, without command output or credentials, in
`codex-daemon.log` in its config directory.

AIU discovers `codex` on PATH, then checks `~/.local/bin`, `/opt/homebrew/bin`, and
`/usr/local/bin` for apps launched from Finder. For another installation location,
set `AIU_CODEX_BIN` to the executable path. Daemon commands use the same
`CODEX_HOME` as the switched credentials. `aiu switch --json` reports the saved
account and daemon outcome without including credentials.

## Dashboard

The window button in the menu bar panel opens the dashboard, a resizable window that remembers its size and position. The sidebar lists every account under its provider with the quota left in its tightest limit. **Overview** shows one card per provider, the resets coming next, and banked resets. Each bar shows the quota left in the provider's colour, hatches the part already spent, and marks where an even pace would stand.

![The dashboard overview](docs/images/dashboard.png)

Select an account for its burn-down chart, a pace dial, every limit, banked reset controls, and the switch, relink and remove actions. The page opens on the account's tightest limit.

![An account page in the dashboard](docs/images/dashboard-account.png)

**Settings** sits at the bottom of the sidebar.

## Banked Codex resets

Codex accounts also support [banked reset management](docs/banked-resets.md):
inspect with `aiu resets codex:NAME`, redeem with `aiu reset codex:NAME --yes`,
or opt into `aiu auto-reset codex:NAME --enabled true --threshold 5` to use an
available reset when a fresh usage reading reports 5% or less remaining. The
per-account threshold accepts 0–99%, defaults to 1%, and can be updated with
`--threshold N` alone. Automatic resets default off and use the same shared Go
backend as every frontend.

## Updates

`aiu update` says whether a newer release exists and prints the command that installs
it. **Settings → Check for updates automatically** does the same thing every six hours
and shows the result in the panel; turn it off and nothing is ever requested.

aiu never replaces itself. A Homebrew install belongs to Homebrew, so it tells you to
run `brew upgrade getparable/tap/aiu`; a build from a clone is told to pull and
`make install`. The check reaches GitHub's public release endpoint and nothing else,
answers from a six-hour cache shared between the panel and the terminal, and a check
that fails never claims an update is available.

## What "use next" means

Both the CLI summary and the menu bar panel name one account per provider to work in
next, and the panel puts a **Switch** button beside it. The ranking is deliberately
lexicographic — two gates first, capacity second — so no plan can buy its way past a
limit that is shut:

1. **Weekly room.** An account whose 7d window is gone is out of the running entirely.
   When every account is gone, the pick becomes the one that comes back first and says
   so instead of recommending a dead account.
2. **The 5h window.** An account that has hit its session limit ranks below every
   account that has not, however large its plan.
3. **The flagship model.** An account out of Fable — or on a plan that has no Fable
   window at all — ranks below one that still has it. The gate only applies when some
   account in the comparison reports such a window, so it never fires on Codex.
4. **Capacity, not percentage.** Within a band, the winner is `7d percent left × plan
   multiplier`: a half-spent Max 20x carries more work than an untouched Pro plan. Only
   a multiplier the plan states itself counts (`Max 20x` → 20, `Max 5x` → 5); every
   other plan weighs one, so those rank on percentages alone.

`aiu --json` carries the verdict as `recommended`, `why` and `allSpent` on the winning
account, so the panel and the CLI can never disagree about it.

## How it stays polite

Reading usage costs no quota, but the endpoints throttle hard. Every AIU process on the machine — CLI, `watch`, the menu bar — shares one cache under a file lock: each account is read at most once every 5 minutes, and a 429 backs that account off for 10 minutes, doubling to an hour.

## Where things live

| What | Where |
| --- | --- |
| Token copies | One macOS Keychain item, service `aiu`, account `aiu-accounts-v1` (or `~/.config/aiu/tokens.json` with `AIU_STORE=file`) |
| Account index, cache, lock | `~/.config/aiu/` |
| Claude Code's login (read; written by `switch` and refresh hand-back, under Claude Code's own refresh lock) | Keychain `Claude Code-credentials` (suffixed per `CLAUDE_SECURESTORAGE_CONFIG_DIR` or `CLAUDE_CONFIG_DIR`, as Claude Code does), `~/.claude.json` |
| Codex's login (same) | `~/.codex/auth.json` |

AIU reads and writes Claude Code's Keychain item through `/usr/bin/security`, exactly as Claude Code does, so the item never has to trust a second app and approving one tool cannot lock out the other. If an older AIU release left the item trusting only AIU, macOS may ask once more when `security` next reads it; after that approval, both tools go through the same trusted tool. A write briefly passes the hex-encoded login as a `security` argument, which macOS shows only to your own processes and root; Claude Code writes large logins the same way.

Keychain access to AIU's own item may prompt for approval when a new build first reads or updates it. `aiu keychain` reports, without prompting, which items macOS would ask about; `aiu keychain allow claude|aiu` triggers that prompt on purpose, and the menu bar app shows the same check in a Keychain Access window at launch and under Settings → Keychain access. Release builds enable cgo for native Keychain access to AIU's own item. Builds without cgo cannot use it and need `AIU_STORE=file`, though they can still read Claude Code's login.

Older AIU builds stored one Keychain item per tracked account. The first run after
upgrading reads those items and copies them into the single `aiu-accounts-v1` item.
macOS may ask once per old item during that migration. If any read or the new write
fails, AIU leaves the old items untouched and can retry. Later runs read only the
single new item, so a rebuilt app needs one Keychain approval rather than one per
account. The old items remain in Keychain, but their tokens may become stale after
AIU refreshes the vault. Each `AIU_CONFIG_DIR` completes its own migration into the
shared vault, adding only missing credentials and preserving newer vault tokens.
Once a configuration has migrated, it no longer reads its legacy items. All
configurations use the same vault lock. Internal organization rekeying preserves
the legacy backups; explicitly removing an account deletes its legacy copies and
prevents another configuration from restoring it during migration.
Run `aiu migrate-keychain` to do the copy explicitly before opening the app; it
accesses only AIU's Keychain items and makes no network requests.
Do not keep an older AIU process running after migration: older builds still write
the per-account items, while the new build reads the vault.

Tokens are only ever sent to Anthropic's and OpenAI's own hosts. There is no telemetry.

## Developing the panel

`AIU_JSON_FIXTURE=/path/to/aiu.json` makes the panel render a saved `aiu --json`
instead of calling the CLI — useful for checking a layout (several organizations on
one address, an expiring login) without touching real accounts.

## Layout

```
cmd/aiu            CLI entry point
internal/core      tokens, OAuth, usage fetch, throttle, switch (tested with fakes)
internal/cli       terminal rendering and commands
macos/AIUBar.swift the SwiftUI panel — a front end that runs the bundled aiu binary
macos/Dashboard.swift the dashboard window, its sidebar and shared views
macos/DashboardPages.swift the overview and account pages
macos/SettingsPage.swift the window's settings page
macos/icon         the app icon source (make icon)
```

## Releasing

Releases ship through Homebrew, across two repositories: this one, and the tap at
[getparable/homebrew-tap](https://github.com/getparable/homebrew-tap). The order matters
— the bottle has to exist before the formula points at it.

> **Forgetting the bottle does not fail.** Homebrew falls back to building from source,
> so the install still succeeds — it just takes minutes and needs Xcode 27, which is the
> prerequisite the bottle exists to remove. Nothing warns you. The only symptom is
> `==> Installing getparable/tap/aiu` where you expected `==> Pouring`, so **step 5 is
> the step that catches it.**

1. **Bump, merge, tag.** Bump `VERSION` in the Makefile in a PR and merge it. Then, on
   `main` with nothing uncommitted:
   ```sh
   make tag
   gh release create v0.3.5 --title "aiu 0.3.5" --latest --notes-file docs/releases/v0.3.5.md
   ```
   `make tag` derives the tag from `VERSION`, so the two cannot disagree — which they have,
   twice: the binary then reports the wrong version and `aiu update` either nags about an
   upgrade that is already installed or never notices the release. It refuses to tag from a
   dirty tree, from anything but `origin/main`, or with a `VERSION` that already shipped.
   CI checks the same thing on every pushed tag, in case one is made by hand.
2. **Build the bottle.** Install a Developer ID Application certificate on the build
   machine first. In the local tap checkout, change the formula's source URL and
   source tarball SHA-256 to v0.3.5 and remove its old `bottle do` block. Keep this
   formula edit local until the new bottle is uploaded. Otherwise Homebrew builds the
   old version again. Homebrew's build sandbox can hide the signing identity from
   `make app`, so sign the installed app outside that sandbox before bottling it.
   Use the Developer ID Application identity shown by
   `security find-identity -v -p codesigning`. The CLI needs its fixed signing
   identifier so Keychain approval persists across upgrades. The verification
   command rejects an ad-hoc signature, a different CLI identifier, or a team
   mismatch between the app and CLI.
   `--build-bottle` is an `install` flag, not a `reinstall` one, so the uninstall is required:
   ```sh
   brew uninstall --force getparable/tap/aiu
   HOMEBREW_NO_AUTO_UPDATE=1 brew install --build-bottle getparable/tap/aiu
   AIU_SIGN_ID='Developer ID Application: Parable, LLC (RB2G649FSL)'
   AIU_BOTTLE_APP="$(brew --prefix aiu)/AIU.app"
   codesign --force --timestamp --identifier io.getparable.aiu.cli \
     --sign "$AIU_SIGN_ID" "$AIU_BOTTLE_APP/Contents/MacOS/aiu"
   codesign --force --timestamp --sign "$AIU_SIGN_ID" "$AIU_BOTTLE_APP"
   make verify-release-signature APP="$AIU_BOTTLE_APP"
   brew bottle --json --no-rebuild \
     --root-url="https://github.com/getparable/aiu/releases/download/v0.3.5" \
     getparable/tap/aiu
   ```
   Keep the `bottle do` block it prints — step 4 needs it.
3. **Upload it under the name Homebrew fetches.** The local file has *two* dashes and the
   URL has *one*; the `.json` manifest spells out both as `local_filename` and `filename`.
   Upload the wrong one and every install quietly compiles instead.
   ```sh
   cp aiu--0.3.5.arm64_golden_gate.bottle.tar.gz aiu-0.3.5.arm64_golden_gate.bottle.tar.gz
   gh release upload v0.3.5 aiu-0.3.5.arm64_golden_gate.bottle.tar.gz
   ```
4. **Publish the formula** in the tap repo. Its source URL and SHA-256 must match the
   tagged source tarball. Add the `bottle do` block from step 2, whose `root_url`
   carries the new version, then commit and push the formula.
5. **Verify it pours**, which is the only thing that proves steps 3 and 4 agree:
   ```sh
   brew update && brew uninstall --force aiu && brew install getparable/tap/aiu
   make verify-release-signature APP="$(brew --prefix aiu)/AIU.app"
   ```
   Expect `==> Pouring aiu-0.3.5.arm64_golden_gate.bottle.tar.gz` and a couple of seconds. If it
   compiles instead, the bottle name or the `root_url` is wrong.

The bottle is built on the maintainer's machine, so it is tagged for that platform —
currently `arm64_golden_gate`. An Intel Mac has no bottle and builds from source, which is why
the Xcode dependency stays on the formula.

### Signed direct downloads

Not set up for direct downloads. Homebrew's own downloads carry no quarantine flag,
but a Developer ID signature on the bottle prevents repeated Keychain approval after
upgrades. Handing someone a `.zip` or `.dmg` directly also needs notarization:

1. **Certificate** (once): Xcode → Settings → Accounts → your team → Manage Certificates → **+** → *Developer ID Application*. Only the team's Account Holder can create one; on a team account, ask them.
2. **Notary credentials** (once): create an app-specific password at [account.apple.com](https://account.apple.com) → Sign-In and Security, then
   ```sh
   xcrun notarytool store-credentials aiu --apple-id you@example.com --team-id YOURTEAMID
   ```
3. **Release**: set the bundle id to a domain you own, then
   ```sh
   make release VERSION=0.3.5 BUNDLE_ID=com.example.aiu
   ```
   This runs the tests, builds a universal app, signs both binaries with the hardened runtime, notarizes, staples, and writes `dist/AIU-0.3.5.zip`. It refuses to start without both of the above.

## Trademarks

Claude is a trademark of Anthropic, PBC. OpenAI and Codex are trademarks of OpenAI. Their logos (via [Simple Icons](https://simpleicons.org), whose [disclaimer](https://github.com/simple-icons/simple-icons/blob/develop/DISCLAIMER.md) applies) are used unmodified and only to label which provider's usage is shown. AIU is not affiliated with or endorsed by either company, and the marks will be removed on request. The AIU app icon contains no third-party marks.

## License

[MIT](LICENSE) © 2026 Michael Visser.

aiu stores and switches credentials for accounts you already hold. It is for one
person managing their own logins; using it to work around a provider's limits is
between you and that provider's terms, not something this license speaks to.
