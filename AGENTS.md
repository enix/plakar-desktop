# AGENTS.md

Guidelines for AI coding agents and contributors working on this repository.

## Project

plakar-desktop is a desktop application (tray icon, cron-like scheduler, notifications) that wraps the [plakar](https://plakar.io) backup CLI for workstations and laptops. It targets Linux. The prototype and phase 1 (the job configuration UI) are complete; their specs remain the reference for the behavior of the application: [`docs/specs/prototype.md`](docs/specs/prototype.md) for the scheduler, runs, state, tray and command line, and [`docs/specs/phase1-job-ui.md`](docs/specs/phase1-job-ui.md) for the web UI. Read both before making any design or implementation change.

## Repository conventions

- **Everything in the repository is written in English**: code, identifiers, comments, log and UI strings, documentation, specs, commit messages and PR descriptions.
- **Markdown prose is not hard-wrapped**: one line per paragraph or list item. Tables and code blocks are formatted normally.
- `README.md` is for users: installation and usage only. Rules for contributors belong here, design in the specs.
- **Specifications live in `docs/specs/`**, one Markdown file per spec (e.g. `docs/specs/prototype.md`). Any significant design decision or behavior change must be reflected in the relevant spec, or in a new one.
- Commit messages follow the Conventional Commits style (`docs: …`, `feat: …`, `fix: …`, `chore: …`). **They determine the next version and the release notes** (cocogitto, `cog.toml`): use `feat` and `fix` only for changes that users see, write their subject for users, and mark breaking changes with `!` or a `BREAKING CHANGE:` footer.

## Design principles (must be respected)

1. **Maximum compatibility with the plakar CLI.** Anything the app does must be doable and inspectable with the regular `plakar` command, and vice versa.
2. **The user's default plakar configuration is the source of truth** (`$XDG_CONFIG_HOME/plakar` or `~/.config/plakar`: `stores.yml`, `sources.yml`, policies). Never use a private `-configdir` and never duplicate store configuration in the app.
3. **Writes to plakar configuration go through the CLI** (`plakar store add|set|rm`, `plakar source …`, `plakar policy …`), never by editing plakar's YAML files directly. Reading them is fine.
4. **Backends are generic.** Stores are referenced by name (`@name`); the app must not contain backend-specific logic (s3, sftp, …) and relies on plugins already installed by the user. Plugin installation is out of scope.
5. **Wrap the `plakar` binary, do not embed kloset.**
6. **App-specific state is kept separate**: configuration in `~/.config/plakar-desktop/`, history and logs in `~/.local/state/plakar-desktop/`, runtime socket in `$XDG_RUNTIME_DIR`.
7. **Browsing and restore use plakar's built-in UI** (`plakar at @store ui -no-spawn`); the app's own web UI only configures jobs and preferences, and shows runs, logs, datastores and retention policies.

## plakar facts worth knowing

- Supported plakar version: ≥ v1.1.8. There is **no built-in scheduler** in plakar 1.1.x (the old agent/scheduler was removed), so scheduling, history and retention orchestration belong to this app.
- Global usage: `plakar [global flags] at <store|@name> <subcommand> …`.
- Backup flags of interest: `-check`, `-tag a,b`, `-ignore <pattern>` (repeatable, gitignore syntax), `-ignore-file <file>`, `-name`, `-job`, `-no-progress`. Several paths can be given in one snapshot.
- Retention: `prune -policy <name> -apply` (dry run without `-apply`), then `maintenance` to actually reclaim space. Named policies are managed with `plakar policy`.
- Passphrase sources: `-keyfile`, store option `passphrase`, store option `passphrase_cmd`, env `PLAKAR_PASSPHRASE`. Without any of them plakar prompts on the TTY, so child processes must be started without a TTY to fail fast instead of hanging.
- `-json` output is only used when stdout is a terminal; when plakar runs with pipes it prints text. **The exit code is authoritative** for run status; text parsing is informational only.
- Exit codes: `0` OK, `1` general error, `64` usage, `65` data/integrity error, `66` store cannot be opened, `77` passphrase/keyfile problem, `78` incompatible store version.
- `plakar ui -no-spawn -addr 127.0.0.1:<port>` prints a URL containing a `plakar_token`; its HTTP API is undocumented and must not be relied on beyond opening the URL and `POST /api/quit`.
- References: [plakar repository](https://github.com/PlakarKorp/plakar), [documentation](https://www.plakar.io/docs/), [scheduling guide](https://www.plakar.io/docs/community/v1.1.0/guides/setup-scheduler-daily-backups/).

## Code layout

Go module `github.com/enix/plakar-desktop`, single binary, single process (tray + scheduler).

| Path | Role |
|---|---|
| `cmd/plakar-desktop` | entry point and subcommands (`run`, `status`, `backup-now`, `configure`, `reload`, `install-autostart`, `version`) |
| `internal/app` | wires everything; implements the tray controller, the IPC handler and runner events; notification rules |
| `internal/config` | `config.yml` loading, defaults and validation (cron parsing, path expansion, `@store` normalization); `Read` / `Edit` change jobs and preferences in the file while keeping comments and layout |
| `internal/plakarcli` | runs plakar without a TTY, parses text output, exit code messages, reads store names from `stores.yml` |
| `internal/runner` | per-store serialized task queue, backup / retention (prune + maintenance) sequences, run logs |
| `internal/scheduler` | 30 s polling scheduler with persisted marks, catch-up, grace delay after startup / resume |
| `internal/state` | `history.jsonl`, `state.json` (marks, pause), run logs and rotation |
| `internal/status` | per-job level computation and aggregation |
| `internal/notify` | `org.freedesktop.Notifications` over D-Bus (logs only when unavailable) |
| `internal/tray` | `fyne.io/systray` menu and generated PNG icons |
| `internal/uimanager` | `plakar ui -no-spawn` processes and `xdg-open` |
| `internal/webui` | job, preferences and run history UI: loopback HTTP server (connections of the current user only, login token, session, Host / Origin / CSRF checks), embedded templates and assets |
| `internal/autostart` | XDG autostart entry (start with the session) |
| `internal/conditions` | on battery (sysfs) and metered connection (NetworkManager over D-Bus) |
| `packaging` | release files: `build.sh` (static binaries, deb, rpm with nfpm), menu entry; `release.sh` (next version and release notes with cocogitto); used by `.github/workflows/release.yml`, which is started by hand |
| `internal/portal` | native folder chooser (`org.freedesktop.portal.FileChooser` over D-Bus) |
| `internal/ipc` | HTTP over the Unix socket `$XDG_RUNTIME_DIR/plakar-desktop.sock` |

Dependencies: `fyne.io/systray`, `github.com/godbus/dbus/v5`, `github.com/robfig/cron/v3`, `gopkg.in/yaml.v3`, `golang.org/x/text` (job names from labels), `github.com/srwiley/oksvg` + `rasterx` (tray icon rendering). Keep the dependency list short; no cgo.

Tray icons are the plakar logo (`internal/tray/assets/plakar-logo.svg`, copied unchanged from the plakar repository; it is PlakarKorp's logo) plus a status badge, rendered at runtime. After changing them, run `make icon-preview` and look at `bin/icon-preview.png`.

## Working on the code

- `make build` (outputs `bin/plakar-desktop`), `make test`, `make test-short` (skips integration tests), `make lint` (gofmt + go vet). Code must be gofmt-clean and pass `go vet` and the tests before committing.
- Start plakar processes with `plakarcli.ProcAttr()` (new session + `Pdeathsig`), and start **and** wait for them from a single goroutine that holds `runtime.LockOSThread()` for the child's lifetime: Linux sends the parent-death signal when the starting thread exits, and Go may otherwise retire that thread while the child still runs.
- Integration tests run the real `plakar` binary when it is in `PATH` (skipped otherwise), always on throwaway stores in `t.TempDir()` with an isolated `-cachedir`.
- Unit tests that need plakar behavior use a fake `plakar` shell script (see `internal/plakarcli` and `internal/runner` tests).
- To try the whole app without touching the real user configuration, point `XDG_CONFIG_HOME`, `XDG_STATE_HOME` and `XDG_RUNTIME_DIR` to a temporary directory (plakar honors `XDG_CONFIG_HOME` too), create a store there with `plakar store add`, and use `plakar-desktop run -no-tray`.
- The tray cannot be tested headless: tray changes must be validated on a real desktop session (GNOME needs the AppIndicator extension).
- Never run destructive plakar commands (`rm -apply`, `prune -apply`, `maintenance`) against a real user store while developing or testing; use a throwaway local store (e.g. `plakar at /tmp/test-store create`).
- Never commit secrets (passphrases, S3 keys, `stores.yml` contents, tokens).
