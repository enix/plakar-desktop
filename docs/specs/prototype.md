# Spec — plakar-desktop prototype

- Status: implemented; tray validated on COSMIC, not tested on GNOME (see §13); followed by [phase 1](phase1-job-ui.md)
- Date: 2026-12-22
- Target: Linux (desktop / laptop), plakar CLI ≥ v1.1.8

## 1. Goal

Provide a lightweight desktop/laptop application that makes [plakar](https://plakar.io) "set and forget":

- schedule regular (cron-like) backups to plakar stores that are already configured;
- see the status of the last backup at a glance through a **tray icon** and **notifications**;
- browse and restore snapshots through **plakar's built-in web UI** (`plakar ui`).

The prototype validates the concept and the architecture; the application's own UI (graphical configuration management, native browser) will come in a later iteration.

## 2. Guiding principles

1. **Maximum compatibility with the plakar CLI.** Everything the application does must be doable / inspectable with the regular `plakar` command, and vice versa.
2. **The user's plakar configuration is the source of truth.** The default configuration is used (`$XDG_CONFIG_HOME/plakar` or `~/.config/plakar`: `stores.yml`, `sources.yml`, policies…). No private `-configdir`.
3. **Generic backends.** The application knows nothing about the specifics of s3, sftp, fs…: it references stores by name (`@name`) and relies on the plugins already installed by the user (`plakar pkg add …`, `plakar login`). Plugin management is out of scope for the prototype.
4. **Wrapper around the `plakar` binary.** kloset is not embedded: the application runs the `plakar` binary found in `PATH` (or at a configured path).
5. **Application-specific state kept separate.** Only the app's jobs, schedules, history and preferences are stored separately, in `~/.config/plakar-desktop/` and `~/.local/state/plakar-desktop/`.

## 3. Scope

### In scope

- Definition of backup jobs (application YAML file).
- Internal scheduler (cron expressions) with catch-up of missed runs.
- Running backups via `plakar at @store backup …`.
- Optional runs of `check`, `prune -policy … -apply` and `maintenance`.
- Run history and logs.
- Tray icon with aggregated status + menu.
- Desktop notifications (failure, overdue, optional success).
- Opening `plakar ui` for a store from the tray.
- Autostart at session login (XDG autostart).

### Out of scope (later iterations)

- Graphical configuration UI (stores, sources, jobs) — configuration is done through the plakar CLI and by editing the application's YAML.
- Installing / updating plakar and its plugins.
- Secret management in the OS keyring (whatever the plakar configuration provides is used).
- Native restore (done through `plakar ui`).
- macOS/Windows support.

## 4. Architecture

A single Go binary `plakar-desktop`, started at session login, running as a single process:

```
┌──────────────────────────── plakar-desktop ────────────────────────────┐
│                                                                        │
│  config ──► scheduler ──► runner ──► exec `plakar …` ──► parser        │
│    ▲            │            │                             │           │
│    │            ▼            ▼                             ▼           │
│  reload      state/history (JSON or SQLite) ◄──────── result          │
│                     │                                                  │
│                     ▼                                                  │
│              status aggregator ──► tray (icon + menu)                  │
│                                 └─► notifier (D-Bus notifications)     │
│                                                                        │
│  tray "Datastores ▸ @x" ──► uimanager ──► `plakar at @x ui -no-spawn`   │
│                                     └─► xdg-open URL+token             │
└────────────────────────────────────────────────────────────────────────┘
```

Proposed Go packages:

| Package | Role |
|---|---|
| `cmd/plakar-desktop` | entry point, flags, subcommands (`run`, `status`, `backup-now`) |
| `internal/config` | loading/validation of the app YAML, reload |
| `internal/plakarcli` | building and running plakar commands, output parsing, exit code mapping; read-only access to plakar YAML files to list stores |
| `internal/scheduler` | cron scheduling, catch-up, run queue |
| `internal/runner` | job sequence (backup → check → prune → maintenance), per-store lock, cancellation |
| `internal/state` | run history, last success per job, logs |
| `internal/status` | aggregated status computation |
| `internal/tray` | StatusNotifierItem icon + menu |
| `internal/notify` | desktop notifications |
| `internal/uimanager` | lifecycle of `plakar ui` processes |

Candidate libraries (to be validated in spikes): `fyne.io/systray` (SNI/D-Bus tray), `github.com/robfig/cron/v3` (cron parsing), `github.com/esiqveland/notify` or `github.com/gen2brain/beeep` (notifications), `gopkg.in/yaml.v3`.

## 5. Application configuration

File: `~/.config/plakar-desktop/config.yml`

```yaml
version: 1

plakar:
  binary: plakar            # path or name in PATH
  extra_args: []            # global options passed to every command (e.g. ["-concurrency", "4"])

conditions:                 # put scheduled runs on hold (§7)
  disable_on_battery: false
  disable_on_metered: true

notifications:
  on_success: false
  on_failure: true
  stale_after: 72h          # alert if no successful backup within this duration

ui:
  idle_timeout: 30m         # stop a plakar ui process 30 min after it was last opened from the tray (0: never)

logs:                       # optional; also applies to the history of runs with errors
  keep_successful: 50       # logs of successful runs kept, per job (0: none)
  keep_errors_days: 365     # runs with errors and their logs
  max_errors_size_mb: 500   # total size of the logs of runs with errors

jobs:
  - name: home              # identifies the snapshots of the job (-job): do not change it afterwards
    label: Home folder      # optional, displayed instead of the name
    enabled: true           # false: keep the job but do not schedule it
    store: "@mys3"          # name of a store defined with `plakar store add`
    paths:
      - ~/Documents
      - ~/Projects
    ignore:                 # passed as -ignore (gitignore syntax)
      - node_modules/
      - .cache/
    ignore_file: ~/.config/plakar-desktop/home.ignore   # optional, -ignore-file
    tags: [laptop, home]
    schedule: "0 * * * *"   # 5-field cron
    catch_up: true          # run at startup / resume if a run was missed
    check: false            # adds -check to the backup
    retention:              # optional
      policy: weekly        # plakar policy (`plakar policy show`)
      schedule: "30 12 * * 0"
```

Rules:

- `store` must reference an existing store from the plakar configuration; the app checks it on load (`plakar store show -json` or by reading `stores.yml`) and reports an error otherwise.
- The file is reloaded on demand ("Reload configuration" menu entry) and when a change is detected (fsnotify, optional).
- A plakar `source` (`plakar source add`) may be used instead of `paths` if the spike shows it is relevant (open question §14).

## 6. Running plakar commands

### Commands used

| Action | Command |
|---|---|
| List stores | read `stores.yml` / `plakar store show -json` |
| Backup | `plakar at @store backup -no-progress -job <job> [-check] [-tag t1,t2] [-ignore p]… [-ignore-file f] <paths…>` |
| Latest snapshot | `plakar at @store ls -latest -job <job>` |
| Check | `plakar at @store check -latest -fast` |
| Retention | `plakar at @store prune -job <job> -policy <p> -apply` then `plakar at @store maintenance` |
| Browse / restore | `plakar [at @store] ui -no-spawn -addr 127.0.0.1:<port>` |

### Execution constraints

- The child process is started **without a TTY** (stdin closed, new session): if no passphrase is available through the configuration (`passphrase`, `passphrase_cmd`) or the environment, plakar fails instead of blocking on a prompt. This case is reported as "passphrase unavailable" (code 77).
- Every plakar child gets `SIGTERM` when plakar-desktop dies, even on a crash or `SIGKILL` (Linux `Pdeathsig`), so no backup or `plakar ui` process is left orphaned. Linux sends that signal when the OS thread that started the child exits, so children are started and waited for from a goroutine locked to its OS thread (`runtime.LockOSThread`) for the child's whole lifetime.
- The user's environment is passed through unchanged (allows `PLAKAR_PASSPHRASE`, AWS variables, etc.).
- stdout/stderr are fully captured into one log file per run.
- Without a TTY, plakar uses its text renderer (`-json` is only active on a terminal): the parser extracts the snapshot ID, duration, volumes and per-path errors (`KO ✘ path: err`). The **exit code is authoritative** for the status; parsing is informational only.
- Only one run at a time per store (in-memory lock); a scheduled run that fires while a run on the same store is in progress is queued (no duplicates).
- Cancellation: SIGINT to plakar and the processes it started, as Ctrl-C does in a terminal, then SIGKILL to plakar after a timeout.

Snapshots of a job are identified with plakar's `-job <job name>` attribute: `ls` and `prune` filter on it, so retention only applies to the job's own snapshots and backups made from the CLI with the same `-job` are recognized.

### Exit code mapping

| Code | plakar meaning | App status | User message |
|---|---|---|---|
| 0 | OK | success (warning if path errors were parsed) | "Backup succeeded" |
| 1 | general error | failure | "Backup failed" + last error line |
| 64 | usage | failure | "Invalid job configuration" |
| 65 | data / integrity | failure | "Integrity check failed" |
| 66 | store unreachable | failure | "Store unreachable" |
| 77 | passphrase / keyfile | failure | "Missing or wrong passphrase" |
| 78 | incompatible store version | failure | "Store version incompatible with this plakar" |

## 7. Scheduler

- Each job has a cron expression (local time).
- `state` keeps, for each job, the time of the last scheduled run and of the last success.
- A scheduled run that is still queued when the application stops stays due: it is handled as a missed run at the next start.
- A schedule that matches no date (e.g. February 30) never runs. A mark more than one hour in the future, left by a wrong clock, is reset to the current time.
- The scheduler polls every 30 s instead of arming timers. For each job operation (backup, retention) it persists a "mark": the time the operation was last scheduled. The operation is due when the next cron occurrence after the mark is in the past. A new job starts counting from the moment the scheduler first sees it (it does not run immediately). A disabled job (`enabled: false`) is not scheduled, and occurrences missed while it was disabled are not caught up when it is enabled again.
- **Catch-up**: an occurrence is considered missed when it is more than two ticks late (the machine was off or asleep, the app was not running, or the scheduler was paused). If `catch_up: true` the job is run once (not once per missed occurrence), otherwise it is skipped until the next occurrence.
- **Grace delay**: nothing runs during the 2 minutes following startup or resume from sleep. Resume is detected from a wall-clock gap between two ticks (the monotonic clock stops during suspend), which needs no D-Bus integration.
- **Conditions**: `conditions.disable_on_battery` (default `false`) and `conditions.disable_on_metered` (default `true`) put scheduled backups and retention on hold, for all stores since the app knows nothing about backends. What is due meanwhile is handled as after a pause: caught up once if `catch_up` is set, skipped otherwise. They are checked when a run is due, never interrupt a run in progress, and do not apply to "Back up now". The reason is shown in the tray, the UI and `status`.
  - On battery: `/sys/class/power_supply` shows a battery of the computer discharging and no charger online.
  - Metered: the `Metered` property of NetworkManager is "yes" or "guess-yes" (e.g. a connection shared by a phone).
  - When the information is not available, runs are not put on hold.
- "Pause" menu: 1 h / until tomorrow / indefinitely; jobs skipped during the pause are caught up on resume if `catch_up` is set.
- "Back up now" runs all enabled jobs, or a chosen job (even disabled), immediately.

## 8. State and history

Directory: `~/.local/state/plakar-desktop/`

- `history.jsonl`: one JSON record per run `{id, job, store, kind (backup|retention), trigger (schedule|catchup|manual), start, end, exit_code, status, message, snapshot_id, bytes_in, bytes_out, path_errors, log_file}`; holds at least the last 1000 runs, plus older runs with errors for `logs.keep_errors_days` (at most 5000) and the last successful backup of each job; rewritten once 1000 runs can be dropped.
- `state.json`: scheduler marks and pause state. An unreadable file is renamed to `state.json.corrupt` and the application starts without it: jobs count from now, as new ones.
- `logs/<run-id>.log`: raw plakar output; retention is set in the `logs` section of the configuration. By default, the logs of the 50 most recent successful runs of each job are kept, and those of runs with errors (failures, warnings, interrupted runs) for one year, or less (oldest deleted first) if they exceed 500 MB in total. It is applied at startup (unless the configuration is invalid) and after each run.
- At startup, if a job has no history, the latest known snapshot is fetched with `plakar at @store ls -latest` (filtered with `-job <job>`) to initialize the state — this takes backups made from the CLI into account.

## 9. Status, tray and notifications

### Per-job states

| State | Condition |
|---|---|
| `running` | a run is in progress |
| `failure` | last run failed |
| `stale` | last success is older than `stale_after` |
| `warning` | last run OK but with path errors |
| `ok` | last run OK |
| `unknown` | never run |
| `paused` | scheduler paused, or scheduled runs on hold (§7) |

The tray icon reflects the most severe state (order: failure > stale > warning > running > paused > ok > unknown); a running backup takes precedence in the icon. Disabled jobs are ignored, and never reported as overdue.

The icon is the official plakar logo (black disc, white mascot), unchanged, with a status badge in the bottom-right corner: green ✓ (ok), blue circular arrows (running), amber ! (warning), orange clock (stale), red ✕ (failure), grey pause bars (paused or on hold), light grey dots (unknown). A transparent ring is cut around the badge so it reads on any panel color, and a faint light outline keeps the black disc visible on dark panels. Icons are rendered at runtime (64 px) from the logo SVG (`internal/tray/assets/plakar-logo.svg`) with a pure-Go rasterizer; at 16–22 px the badge color carries the status, its symbol is only readable at larger sizes. `make icon-preview` writes a contact sheet of all icons.

### Tray menu

```
● Last backup: 2 h ago (home → @mys3)   (opens the log of this run, see phase 1)
─────────────
Back up now                   ▸ All / home / …
Pause                         ▸ 1 h / Until tomorrow / Resume
─────────────
Jobs                          ▸ home: OK 2 h ago — next 14:00   (opens the log of its last run)
Datastores                    ▸ @mys3 (default) — jobs: home / @nas …
─────────────
New job…                      (opens the job editor, see phase 1)
Configure…                    (opens the job configuration UI, see phase 1)
Reload configuration
Open configuration folder
─────────────
Quit
```

### Notifications

- Run failure: always (title = job, body = message from §6, "View log" action).
- Transition to `stale`: once per period, with a reminder every 24 h.
- Success: if `notifications.on_success` is set.
- Recovery after a failure: "Backup restored" notification. A backup with path errors is not a recovery: it is notified as such, once.

## 10. `plakar ui` integration

- `plakar ui` is not backend-specific, but it serves a single store per process (no store switcher in the UI). The tray therefore has a "Datastores" submenu, below the "Jobs" one, listing every store: the stores of the plakar configuration (the `default` one is marked), stores referenced by jobs but missing from it, and — when no named default exists — plakar's implicit default store (`PLAKAR_REPOSITORY` or `~/.plakar`) as "Default store" (started without `at`). Each entry shows the jobs using the store.
- Clicking a store starts (or reuses) a `plakar at @store ui -no-spawn -addr 127.0.0.1:<free port>` process. Errors (e.g. the store cannot be opened) are shown as notifications.
- The list is built when the menu is built: stores added with `plakar store add` appear after "Reload configuration".
- The full URL including `plakar_token` is read from the process output and opened with `xdg-open`.
- One process per store. It is stopped (SIGINT, then SIGKILL after 5 s) when the app exits, or `ui.idle_timeout` (default 30 min, 0 disables) after it was last opened from the tray: the app does not see browser traffic, so opening the store again from the tray resets the timer, and a stopped UI is restarted on the next click. Closing the browser tab does not stop it. The "Quit" button of plakar's web UI also stops the process; the app notices and starts a new one on the next click.
- This UI allows browsing snapshots and previewing / downloading files and directories; it is the prototype's "restore" feature.

## 11. Startup and application CLI

- `plakar-desktop run`: starts tray + scheduler (default command).
- `plakar-desktop status`: prints job status (text / `-json`) — useful for debugging and scripts.
- `plakar-desktop backup-now [job]`: asks the running instance to start a backup (Unix socket at `$XDG_RUNTIME_DIR/plakar-desktop.sock`); only one instance is allowed, which a lock on `plakar-desktop.sock.lock` ensures.
- `plakar-desktop backup-now [job]` without a running instance runs the backup synchronously (one-shot mode) and records it in the history. A running instance is detected with its lock: if it does not answer, the command fails instead of running the backup in parallel.
- `plakar-desktop reload`: asks the running instance to reload its configuration; fails with the error if the configuration is invalid.
- `plakar-desktop configure`: opens the job configuration UI of the running instance (see [phase 1](phase1-job-ui.md)).
- `plakar-desktop install-autostart`: writes `~/.config/autostart/plakar-desktop.desktop`, like the "Startup" preference of the UI.
- `plakar-desktop run -open`: also opens the configuration UI; if an instance is already running, only opens its UI. This is what the applications menu entry of the packages runs.
- `plakar-desktop run -no-tray`: scheduler and notifications without a tray icon (headless testing, desktops without StatusNotifierItem support).

### Packaging

`packaging/build.sh <version>` (`make dist`) builds, for amd64 and arm64, a static binary, a deb and an rpm with [nfpm](https://nfpm.goreleaser.com), and `SHA256SUMS`. Packages install the binary in `/usr/bin`, a menu entry, the icon and the licenses of the included modules. They depend on `xdg-utils` and only recommend `plakar`, which can be installed by other means. They do not enable the start with the session, which is a choice of each user.

Releases are made by the `Release` GitHub workflow, started by hand from `main`. The version and the release notes come from the Conventional Commits since the last version, computed by [cocogitto](https://docs.cocogitto.io) (`cog.toml`, `packaging/release.sh`): `fix` increments the patch number, `feat` the minor one, a breaking change the major one, or the minor one before `1.0.0`. The version can also be chosen by hand, e.g. for `1.0.0`. The notes of a version cover all changes since the last stable version, release candidates included, and leave out the commit types that do not concern users (`docs`, `chore`, `ci`, `test`, `style`, `build`).

`cog bump` itself is not used: it would push an unsigned changelog commit and a tag to `main` before the build. The tag is created with the release, at the end, and there is no `CHANGELOG.md`: the releases page is the changelog. The workflow publishes nothing if there is nothing to release, if the version exists, or if the tests or the installation of a package fail.

## 12. Delivery plan

| Step | Content | Done when |
|---|---|---|
| 0. Spikes | SNI tray on GNOME (AppIndicator extension) and KDE; D-Bus notifications; parsing of `backup`/`ls` text output on plakar 1.1.8; behavior without a TTY when the passphrase is missing | notes added to §13 of this spec |
| 1. Skeleton | Go module, `config`, `plakarcli` (exec + exit codes), `backup-now` command in one-shot mode | a backup started from the app shows up in `plakar ls` |
| 2. Scheduler + state | cron, catch-up, history, logs | reliable hourly backups, catch-up after sleep |
| 3. Tray + notifications | status icon, menu, notifications | status visible, notification on failure |
| 4. plakar ui | uimanager, browser opening | snapshot browsing from the tray |
| 5. Retention + polish | scheduled prune/maintenance, pause, autostart, `status` | prototype usable day to day |

## 13. Spike notes

### plakar CLI (2026-12-22, plakar v1.1.8, Linux)

Tested against a throwaway local `fs` store (`plakar at <dir> create`), with `PLAKAR_PASSPHRASE` set in the environment.

| Test | Result |
|---|---|
| `create`, `backup -tag`, `ls`, `ls -latest`, `check -fast` | exit 0 |
| `restore -to <dir> <snapshot>` | exit 0, restored tree identical to the source |
| No passphrase, no TTY (`setsid`, stdin from `/dev/null`) | prints `repository passphrase:` then `plakar: inappropriate ioctl for device`, **exit 77**, no hang |
| Wrong passphrase | `plakar: failed to unlock repository`, **exit 77** |
| Non-existent store | `plakar: failed to open the repository at …`, **exit 66** |
| `-json` with stdout on a pipe | text output, not JSON (confirms §6) |
| `ui -no-spawn -addr 127.0.0.1:<port>` | prints `launching webUI at http://127.0.0.1:<port>?plakar_token=<uuid>`; `GET /api/info` with `Authorization: Bearer <token>` returns 200 |

Text output observed:

```
9cd2e238: OK ✓ /path/to/data/a.txt
9cd2e238: backup completed without errors in 74.408246ms (in: 0 B, out: 2.6 MiB)
9cd2e238: check completed without errors in 6.686299ms (in: 4.0 KiB, out: 0 B)
```

`ls` / `ls -latest` line format: `<RFC3339 timestamp>   <short snapshot id>   <size>   <duration> <path>`, e.g. `2026-12-22T13:04:53Z   9cd2e238      12 B        0s /path/to/data`.

Implications:

- Running plakar without a TTY is a valid fail-fast strategy for missing passphrases (exit 77); the exit code mapping in §6 is confirmed for 66 and 77.
- The summary line `<id>: <command> completed without errors in <duration> (in: <size>, out: <size>)` provides the snapshot ID, duration and volumes.
- An unreadable file produces `<id>: KO ✘ <path>: <error>` (note the `✘` character) and the summary `backup completed with 1 error in …`, **with exit code 0**: the app reports it as a warning.
- A backup path that does not exist fails before any snapshot is created: `plakar: failed to create an importer for <path>: … no such file or directory`, exit 1.
- `-job <name>` set on `backup` is usable as a filter by `ls` (including with `-latest`) and `prune`; several paths in one backup produce a single snapshot whose root is their common parent.
- `backup` emits one `OK ✓` line for every parent directory of the backed-up paths, up to `/`: the number of `OK ✓` lines is not the number of files.
- On its very first run, plakar prints a welcome message about its daily security update check (disable with `plakar -disable-security-check`). The parser must ignore unknown lines, and the app may want to run that check itself rather than relying on output.
- The `plakar ui` integration described in §10 works as specified.
- The developer machine's default plakar configuration has no store and no plugin installed: development uses local `fs` stores; S3 testing requires `plakar pkg add s3` (which needs `plakar login`) followed by `plakar store add`.

### End-to-end run without tray (2026-12-22)

`plakar-desktop run -no-tray` was run in an isolated XDG environment (plakar configuration, state and runtime directories in a temporary folder) with two jobs: a valid `fs` store with an every-minute schedule, and a store whose location does not exist. Observed: single-instance enforcement, `backup-now` through the socket, `status` output, failure mapped to "Store unreachable" (exit 66), catch-up at the end of the grace delay then on-time scheduled runs, per-run logs, clean shutdown on SIGTERM (socket removed). The session bus had no notification daemon, so notifications were only logged.

### Tray and notifications

COSMIC (2026-12-22): the tray menu entries work, validated by hand on a real session.

GNOME: pending. GNOME does not show StatusNotifierItem icons natively: the "AppIndicator and KStatusNotifierItem Support" extension (`appindicatorsupport@rgcjonas.gmail.com`, installed by default on Ubuntu) is required. To validate: icon display and dynamic icon updates with `fyne.io/systray`, menu behavior, desktop notifications with actions via `org.freedesktop.Notifications`, and the fallback when no StatusNotifierWatcher is available (notifications only, with a warning).

## 14. Open questions

1. ~~Jobs based on `paths` or on plakar `sources`~~ — resolved for phase 1: `paths`; sources may be supported later.
2. ~~Identifying a job's snapshots~~ — resolved: `-job <job name>`, verified with `ls` and `prune`.
3. ~~History format~~ — resolved: JSONL for the prototype.
4. ~~Should store options be exposed (generic key=value editing through `plakar store set`)?~~ — resolved: no, stores are configured with the plakar CLI.
5. ~~Behavior when `plakar` is missing or too old~~ — resolved: degraded mode; the app keeps running and shows a critical notification (missing binary) or a warning (version older than v1.1.8).
6. "Until tomorrow" pause currently ends at midnight; should it end at a configurable morning time instead?
7. ~~Lifetime of `plakar ui` processes~~ — resolved: stopped 30 min (configurable) after they were last opened from the tray, and killed with the app (`Pdeathsig`). Measuring real browser activity would need a local HTTP relay; not planned for the prototype.
