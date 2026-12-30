# Claude Code in a lease

`berth up IMAGE --claude`, run in a project folder, gives you a lease where Claude Code is installed, logged in, set up like on your machine, with the code of
that folder and the Claude sessions of that folder. Sessions you make in the lease come back to your machine. It is built from the pieces berth already has
(the official installer, a copy over your own Kubernetes connection, `sync:` and `init:`), and all of it works without a person at the keyboard, so an agent or
an MCP server can start a host the same way.

```
cd ~/work/vinny5
berth up debian13 --claude          # install, login, config, code, sessions
berth claude                        # open claude in the lease's copy of the folder
berth claude -- --resume            # arguments after -- go to claude
berth down LEASE                    # brings new sessions home first
```

`--claude=config` is the lighter mode for an agent: Claude Code, the login and the config only, with no code and no sessions. `--claude-dir DIR` names the
project folder when you are not in it, and `--no-claude-pullback` leaves the sessions made in the lease there. Flags go before the image for `berth run`:
`berth run --claude debian13 CMD` runs CMD in the project folder and brings the sessions back before the lease is removed. Write `--claude=config`, with the
equals sign: `--claude config` is the flag `--claude` followed by the argument `config`.

## What happens, in order

1. **Install.** The official installer (`curl -fsSL https://claude.ai/install.sh | bash -s -- VERSION`) runs in the lease as an init step. It needs `bash` and
   `curl`; with a toolbox they are added to the lease's tools with a note, and the class must be allowed them. The version is `claude: {version: ...}` in your
   config: `auto` (the default) is the version of the `claude` on your machine, so a session can be resumed by the same release; `latest`; or `2.1.358`. A
   `claude` already there in that version is left alone, in another version it is installed over.
2. **The login.** `~/.claude/.credentials.json` is copied as a plain, writable file with mode 0600 (it is sent over stdin, never in an argument list, and never
   printed). If your config delegates `CLAUDE_CODE_OAUTH_TOKEN` under `env:`, that is used instead and no file is copied. On a Mac the login is in the Keychain, not
   in a file: run `claude setup-token`, then `berth secret create CLAUDE_CODE_OAUTH_TOKEN` and list that name under `env:`. `claude: {credentials: false}` copies
   nothing and you log in inside the lease with `/login`.
3. **The config pack** goes to `~/.claude` in the lease: `settings.json`, `CLAUDE.md`, `skills`, `agents`, `commands`, `rules`, `keybindings.json`,
   `statusline*.sh` and `plugins`, or the names you list under `claude: {config: [...]}` (globs allowed, names directly under `~/.claude`; the login and `projects`
   are refused there). Plugin git metadata and the plugin catalog caches are left out. A skill or agent that is a symlink to a folder elsewhere is sent as that
   folder's content. Over `max` (300 MB by default) the pack is skipped, with a message that names its largest parts.
   - **Paths are rewritten on your machine.** Every JSON file of at most 1 MiB in the pack has your home path (`/home/you`) replaced by the lease's
     (`/home/runner`) in its string values: `installed_plugins.json` and `known_marketplaces.json` (they hold absolute paths), and hook and status line commands in
     `settings.json`. Text files such as `CLAUDE.md` are sent as they are.
   - **`~/.claude.json`** is not copied; a trimmed one is made. It keeps your user-level `mcpServers` and a few preferences (`theme`, `verbose`, `editorMode`,
     `preferredNotifChannel`, `autoCompactEnabled`, `diffTool`, `showSpinnerTree`, `lastOnboardingVersion`), marks onboarding done, and holds one project entry,
     for the lease's project folder, with the decisions you made for the folder on your machine (`allowedTools`, enabled MCP servers) and the folder trusted, so
     the first start does not stop at the trust question. It drops the account (`oauthAccount`, `userID`, `machineID`), feature-flag and usage caches, tips
     history and the statistics of every other folder. Your MCP servers can hold tokens in their `env`: they go to your own lease, like `settings.json`.
4. **The code** (full mode) goes to `work/<folder name>` in the lease (`BERTH_WORKDIR` if you set it). In a git repository that is the files git does not ignore
   (tracked files and untracked ones that are not in `.gitignore`: no `node_modules`, `dist`, logs) plus `.git`, so git works in the lease; `.git` is left out, with
   a message, when with it the code would pass `max`. A folder that is not a git repository is copied whole except `node_modules`. A **`.berthignore`** (the syntax of `.gitignore`, applied after it) in the project
   leaves out more and can bring back files `.gitignore` ignores (`!.env.local`): see [config.md](config.md#sync). The same `gitignore: true` option is available on any `sync:` entry.
5. **The sessions** (full mode) of the folder, `~/.claude/projects/<key>/` on your machine, go to the key of the lease folder: the transcripts, each session's
   `<id>/` folder (subagent transcripts, tool results) and `memory/`. Nothing in a transcript is changed. Claude Code keys sessions by the working directory, which is the
   absolute path with every character that is not a letter or a digit replaced by `-`: `/home/you/work/vinny5` is `-home-you-work-vinny5`, and the lease's copy
   `/home/runner/work/vinny5` is `-home-runner-work-vinny5`. That rename is why a plain copy of `~/.claude/projects` would not work.
   (Claude Code also shortens very long keys and adds a hash; berth does not handle that form.)
   **Transcripts are big, so by default berth sends the newest sessions that fit under their own cap** (`sessions: recent`, `sessions_max: 150MB`, smaller than the pack
   cap): sessions are taken newest first (by the time the transcript was last written), a session being its `<id>.jsonl` and its `<id>/` folder, and it stops at the first
   one that does not fit, so what goes is the recent stretch and never a newer session skipped for an older small one. It says what it did in plain words, for example
   `claude: sessions: sent the 7 newest of 41 (212 MB); 34 older ones (227 MB) stay on your laptop; raise claude: {sessions_max: ...} or send them all with --claude-sessions all`.
   When not even the newest fits it sends none, and names the three largest (size, id and date). `sessions: all` (or `--claude-sessions all`) sends everything and ignores
   the cap with a warning; `sessions: none` (or `--claude-sessions none`) sends no sessions. `memory/` always goes along and counts in the cap.

**A second start with a persistent home (`--home`) sends only what changed.** The config pack and the sessions are compared with what the lease already holds (size and
modification time of each file, from one listing command) and only the files that are missing or differ are sent. The **code is not**: it goes to `/home/runner/work/<folder>`
(`BERTH_WORKDIR`), and that is a volume of its own that every lease gets empty, even with `--home`, so there is nothing to compare with and the code is always a full copy
(compressed, and over several connections when it is big). Keeping the code on the persistent home instead would make it a delta too; that is a decision about where code lives, not made here.
Files berth rewrites on the way are compared by size and time too; files berth rewrites on the way (plugin paths in JSON) are
compared by the size they will have and the time of the file they come from, and the few files made in memory are sent every time. The lines say it:
`claude: config: 90 MB checked, 0 changed (nothing sent)`, `claude: sessions: 64 MB checked, 1 changed (1 file, 40 KB sent)`. See [config.md](config.md#sync).

The start prints one line when it is done, like `claude: config 12 MB, 4 sessions (3 MB), code 38 MB -> work/vinny5`.

## Sessions come back

When the last shell, command or job of a `--claude` lease closes, berth brings back the sessions made in the lease. It also does it for `berth down` and
`berth run`, and by hand with `berth claude pull [LEASE]`. Only files changed since the lease started are taken from the lease.

The merge only ever adds or lengthens. A transcript only grows, so:
- a file you do not have is copied;
- a file the lease made longer, whose beginning is your file, replaces yours;
- a file that is the same, or longer here, stays;
- a file that changed in both places is kept as yours, and the lease's version is saved next to it as `<id>.from-<lease>.jsonl` (the message says so).

Nothing on your machine is deleted or shortened. Two leases pulling into the same folder is safe: files are written to a temporary name and renamed, and the
rules above give the same result in either order.

**A lease is not trusted.** It runs whatever code you (or an agent) put in it, so what it sends back is checked, and nothing it says decides a place on your machine:
- Where sessions go is recorded on your machine when the lease starts (under your cache folder, `berth/claude`, mode 0600, one file per pod: namespace, lease name
  and pod UID). The key is worked out from that folder; the marker file in the lease (`~/.berth-claude.json`) is only a hint for `berth claude` and for the start time.
- A lease started by another machine, or before berth kept that record, brings nothing back by itself: `berth claude pull LEASE --claude-dir DIR` names the folder.
- Only files of the shapes Claude Code writes are accepted: `<uuid>.jsonl` at the top, and files below `<uuid>/` and `memory/` with plain names (letters, digits,
  `.`, `_`, `-`, space). Everything else (a `notes.txt`, a name with `;` or a newline, `..`, absolute paths, links, devices) is skipped and counted:
  `claude: 2 files from LEASE did not look like Claude sessions and were not brought back`.
- Files are accepted up to 256 MiB each and 1 GiB per pull, created new with mode 0600, and written through a file system root, so not even a symlink in your
  project folder can lead a write out of it.

## What to know

- **Secrets.** Transcripts keep whatever a tool printed, and the config pack and `~/.claude.json` can hold tokens. Everything travels over your own Kubernetes
  connection into your own lease and is never stored in the cluster. Do not use `--claude` in a lease shared with people you do not trust.
- **The login is a copy.** If Claude Code rotates the refresh token in the lease, the laptop's copy may stop working (this is not verified). If your laptop gets
  logged out after a lease used the login, switch to a long-lived token: `claude setup-token`, `berth secret create CLAUDE_CODE_OAUTH_TOKEN`,
  `env: [{name: CLAUDE_CODE_OAUTH_TOKEN}]`, and `claude: {credentials: false}`.
- **The lease ends after your last shell closes** (30 seconds by default). An agent that must keep working runs as a job (`berth exec -d LEASE claude -p ...`),
  which keeps the lease alive.
- **Not covered:** a real login, `claude --resume` listing the copied sessions, and arm64 leases are not tested here (the e2e tests start Claude only with
  `--version`).

## Config

```yaml
claude:
  credentials: true      # copy ~/.claude/.credentials.json (0600); false: log in inside the lease
  max: 300MB             # cap for the config pack and the code, each
  sessions: recent       # recent (the newest that fit under sessions_max) | all (ignore the cap) | none. Flag: --claude-sessions
  sessions_max: 150MB    # cap for the sessions in recent mode
  version: auto          # auto | latest | stable | 2.1.358
  config: [settings.json, CLAUDE.md, skills, agents, commands, rules, keybindings.json, "statusline*.sh", plugins]   # the default list
```

`berth info` shows what `--claude` would bring; `berth config check` lints the section.
