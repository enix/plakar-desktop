# Spec — plakar-desktop prototype

- Status: draft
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
- Advanced run conditions (AC power, metered network), macOS/Windows support, packaging.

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
│  tray "Browse…" ──► uimanager ──► `plakar at @store ui -no-spawn`       │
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

notifications:
  on_success: false
  on_failure: true
  stale_after: 72h          # alert if no successful backup within this duration

jobs:
  - name: home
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
| Backup | `plakar at @store backup [-check] [-tag t1,t2] [-ignore p]… [-ignore-file f] <paths…>` |
| Latest snapshot | `plakar at @store ls -latest` (or `ls` + parsing) |
| Check | `plakar at @store check -latest -fast` |
| Retention | `plakar at @store prune -policy <p> -apply` then `plakar at @store maintenance` |
| Browse / restore | `plakar at @store ui -no-spawn -addr 127.0.0.1:<port>` |

### Execution constraints

- The child process is started **without a TTY** (stdin closed, new session): if no passphrase is available through the configuration (`passphrase`, `passphrase_cmd`) or the environment, plakar fails instead of blocking on a prompt. This case is reported as "passphrase unavailable" (code 77).
- The user's environment is passed through unchanged (allows `PLAKAR_PASSPHRASE`, AWS variables, etc.).
- stdout/stderr are fully captured into one log file per run.
- Without a TTY, plakar uses its text renderer (`-json` is only active on a terminal): the parser extracts the snapshot ID, duration, volumes and per-path errors (`KO ✗ path: err`). The **exit code is authoritative** for the status; parsing is informational only.
- Only one run at a time per store (in-memory lock); a scheduled run that fires while a run on the same store is in progress is queued (no duplicates).
- Cancellation: SIGINT to the process, then SIGKILL after a timeout.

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
- **Catch-up**: at startup and on resume from sleep (logind `PrepareForSleep` signal via D-Bus, or clock-jump detection as a fallback), if `catch_up: true` and a scheduled occurrence was missed, the job is run once (not once per missed occurrence), after a 2-minute grace delay.
- "Pause" menu: 1 h / until tomorrow / indefinitely; jobs skipped during the pause are caught up on resume if `catch_up` is set.
- "Back up now" runs all jobs (or a chosen job) immediately.

## 8. State and history

Directory: `~/.local/state/plakar-desktop/`

- `history.db` (SQLite) or `history.jsonl` for the prototype: one record per run `{id, job, store, kind (backup|check|prune|maintenance), trigger (schedule|catchup|manual), start, end, exit_code, status, snapshot_id, bytes_in, bytes_out, path_errors, log_file}`.
- `logs/<run-id>.log`: raw plakar output; rotation (keep N=50 runs / 30 days).
- At startup, if a job has no history, the latest known snapshot is fetched with `plakar at @store ls -latest` (filtered by the job's tags) to initialize the state — this takes backups made from the CLI into account.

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
| `paused` | scheduler paused |

The tray icon reflects the most severe state (order: failure > stale > warning > running > paused > ok > unknown), with `running` shown as an overlay (animated icon or badge).

### Tray menu

```
● Last backup: 2 h ago (home → @mys3)
─────────────
Back up now                   ▸ All / home / …
Pause                         ▸ 1 h / Until tomorrow / Resume
Browse snapshots              ▸ @mys3 / @nas …
─────────────
Jobs                          ▸ home: OK 2 h ago — next 14:00
Last log                      (opens the file in the default editor)
Reload configuration
Open configuration folder
─────────────
Quit
```

### Notifications

- Run failure: always (title = job, body = message from §6, "View log" action).
- Transition to `stale`: once per period, with a reminder every 24 h.
- Success: if `notifications.on_success` is set.
- Recovery after a failure: "Backup restored" notification.

## 10. `plakar ui` integration

- From the "Browse snapshots" menu, the app starts (or reuses) a `plakar at @store ui -no-spawn -addr 127.0.0.1:<free port>` process.
- The full URL including `plakar_token` is read from the process output and opened with `xdg-open`.
- One process per store, stopped when the app exits or after inactivity (`POST /api/quit` or signal).
- This UI allows browsing snapshots and previewing / downloading files and directories; it is the prototype's "restore" feature.

## 11. Startup and application CLI

- `plakar-desktop run`: starts tray + scheduler (default command).
- `plakar-desktop status`: prints job status (text / `-json`) — useful for debugging and scripts.
- `plakar-desktop backup-now [job]`: asks the running instance to start a backup (Unix socket at `$XDG_RUNTIME_DIR/plakar-desktop.sock`); only one instance is allowed.
- `plakar-desktop install-autostart`: writes `~/.config/autostart/plakar-desktop.desktop`.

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
- The summary line `<id>: <command> completed without errors in <duration> (in: <size>, out: <size>)` provides the snapshot ID, duration and volumes; a failing variant still needs to be captured.
- `backup` emits one `OK ✓` line for every parent directory of the backed-up paths, up to `/`: the number of `OK ✓` lines is not the number of files.
- On its very first run, plakar prints a welcome message about its daily security update check (disable with `plakar -disable-security-check`). The parser must ignore unknown lines, and the app may want to run that check itself rather than relying on output.
- The `plakar ui` integration described in §10 works as specified.
- The developer machine's default plakar configuration has no store and no plugin installed: development uses local `fs` stores; S3 testing requires `plakar pkg add s3` (which needs `plakar login`) followed by `plakar store add`.

### Tray and notifications (target desktop: GNOME)

Pending. GNOME does not show StatusNotifierItem icons natively: the "AppIndicator and KStatusNotifierItem Support" extension (`appindicatorsupport@rgcjonas.gmail.com`, installed by default on Ubuntu) is required. To validate: icon display and dynamic icon updates with `fyne.io/systray`, menu behavior, desktop notifications with actions via `org.freedesktop.Notifications`, and the fallback when no StatusNotifierWatcher is available (notifications only, with a warning).

## 14. Open questions

1. Jobs based on `paths` (app config) or on plakar `sources` (`plakar source add`)? Sources maximize CLI compatibility, but how they are used with `backup` needs to be verified.
2. Identifying a job's snapshots: dedicated tags (`-tag plakar-desktop:home`) or `-job home` / `-name` (cleaner, to be verified with `ls` / `prune -group-by`).
3. History format: is JSONL enough for the prototype, or SQLite from the start?
4. Should store options be exposed in the prototype (generic key=value editing through `plakar store set`)?
5. Behavior when `plakar` is not found or its version is < 1.1.8: blocking error or degraded mode?
