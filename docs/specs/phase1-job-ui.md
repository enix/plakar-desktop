# Spec — phase 1: job configuration UI

- Status: implemented and validated on the COSMIC desktop (2026-12-22)
- Date: 2026-12-22
- Builds on: [prototype](prototype.md)

## 1. Goal

Create, edit, disable and delete backup jobs from a graphical interface instead of editing `config.yml` by hand. Datastores keep being configured with the plakar CLI.

## 2. Decisions

| Topic | Decision | Reason |
|---|---|---|
| UI technology | web UI served by `plakar-desktop` on the loopback interface, opened in the default browser | pure Go, single binary, no cgo, consistent with `plakar ui`; can be wrapped in a webview later |
| Datastores | read-only, taken from the plakar configuration | plakar's configuration is the source of truth |
| What a job backs up | `paths`; plakar sources may come later | keeps the current job format |
| Retention policies | select an existing plakar policy; creation stays in the CLI | same rule as datastores |
| Scope | jobs first, then the run history and logs (step 4) and the preferences (step 5) | smaller first usable version |

### Out of scope

- Creating or changing stores, sources and policies.
- Remote access: the UI is only reachable from the local machine.

## 3. Configuration file

`config.yml` remains the only source of truth: the UI is an editor for it, and editing it by hand stays supported.

### New job settings

| Key | Default | Meaning |
|---|---|---|
| `label` | none | text displayed instead of `name` in the tray, notifications and UI |
| `enabled` | `true` | `false` keeps the job without scheduling its backups and retention; it can still be run by hand |

### Job identity

`name` is passed to plakar as `-job` and is the filter used by `ls` and `prune`. Renaming a job would silently exclude its existing snapshots from retention, so the UI fixes the name at creation and only `label` can change. The creation form proposes a name derived from the label.

Deleting a job removes it from the configuration only: its snapshots stay in the store and are no longer subject to retention. The confirmation says so. A job created later with the same name and store takes these snapshots over.

### Writing rules

Implemented by `config.Read` and `config.Edit`:

- Values are read as written (`~` is not expanded, defaults are not applied), so that saving a form does not rewrite what the user did not touch.
- Comments, blank lines, key order and formatting of untouched values are kept. Indentation and spacing before comments may be normalized to the YAML encoder's style.
- Each read returns a revision (hash of the content). An edit based on another revision is refused as a conflict and nothing is overwritten.
- The result is fully validated before being written; the file is replaced atomically, keeping its permissions and following symbolic links.
- The result is decoded again and compared with the intended change. If they differ (YAML anchors or merge keys shared between jobs, several documents), the edit is refused and the user is asked to edit the file by hand.
- An error on one setting is reported with the key of that setting, so that the form can show it next to the field. A file with an invalid job can be opened, and saved once every job is valid.

After a successful edit the application reloads its configuration, as "Reload configuration" does. A run in progress finishes with the settings it started with. A queued run takes the current settings of its job when it starts; it is skipped if the job was deleted, if it no longer has a retention (retention runs), or if it was disabled (scheduled runs).

## 4. Web server

- Runs inside the existing process, listening on `127.0.0.1` on a free port. It is started when the UI is first opened. The IPC Unix socket is not usable from a browser and remains dedicated to the CLI.
- Opening the UI uses a URL with a single-use random token (valid 5 minutes), exchanged for a session cookie (`HttpOnly`, `SameSite=Strict`) and removed from the address bar by a redirect. A session ends after 12 hours without a request, or when the application stops.
- Every request must carry the session cookie and a `Host` header equal to the listening address (protection against DNS rebinding). Requests that change something must also carry a matching `Origin` and a CSRF token.
- A strict `Content-Security-Policy` is set; no resource is loaded from the network.
- Pages are rendered with `html/template`, with assets embedded in the binary and a small amount of plain JavaScript; no Node toolchain.
- Store locations and options may contain credentials: only store names are sent to the browser.
- Only connections made by the user running the application are accepted: the owner of the other end is read from `/proc/net/tcp`, and the connection is closed if it is another user or cannot be found. The loopback interface is shared by all users, and what opens a session can leak to them: the token is visible in the arguments of `xdg-open`, and browsers send cookies to every port of a host, so another web server running on `127.0.0.1` and visited with the same browser can read the session cookie.
- Known limit: a sandboxed program of the same user that has access to the network could still use a leaked cookie.

Entry points: "Configure…" and "New job…" in the tray, and `plakar-desktop configure`, which asks the running instance for an address and opens it (`-print-url` prints it instead).

## 5. Screens

The header of every page links to the jobs, the history and the preferences, and has a "Dark theme" switch. The UI follows the theme of the desktop until the switch is used; switching back to the theme of the desktop follows it again. The choice belongs to the browser: it is kept in a cookie (browser storage depends on the port, which changes at each start), not in `config.yml`.

### Jobs

One row per job: label, store, state, last success, next run. Actions: back up now, edit, duplicate, enable / disable, delete. Datastores are listed below, read-only, with the jobs using them and an "Open in Plakar UI" button. Retention policies come next, also read-only: what each one keeps, its filters and the jobs using it. A policy that a job uses but that plakar does not know is listed with a warning, since the retention of that job fails.

plakar stores the `since` and `before` filters of a policy as fixed dates, even when they were given as a duration (`since='3 months'`): the page shows the stored date.

The list shows the content of the file, combined with the status of the loaded jobs. When the file was changed by hand and not reloaded, or is invalid, the page says so and offers to reload it. The state is refreshed every 5 seconds.

Without any store, the page explains how to create one with `plakar store add` and `plakar at @name create`, and offers to check again.

### Run history and logs

Each job has a "History" page listing its backup and retention runs, newest first, 50 per page: start time, operation, what started it, result, duration, amount written. Runs in progress come first. The "History" page of the header covers all jobs, including deleted jobs. The history holds at least the last 1000 runs started by the application, and runs with errors for `logs.keep_errors_days` (one year by default); backups made directly with the plakar CLI are not listed.

Each run has a page with its details and its log. The page of a run in progress is refreshed every 2 seconds, with the time elapsed so far. It opens at the end of the log and follows it as long as the user stays at the bottom of the page; scrolling up stops following. Selecting text in the log suspends its update, not that of the details. plakar writes one line per file, so logs can be very long:

- the page shows the last 512 KiB, and the whole log is available as plain text;
- "Hide files without error" filters out the `OK ✓` lines over the whole log, which leaves the errors and the summary.

Logs are deleted before the history (see the [prototype](prototype.md) §8); the page of a run says when its log is gone. A failed job links to the log of its last run from the job list. The first line of the tray menu opens the log of the run it is about: the run in progress, else the last failure if a job has failed, else the last successful backup. Each line of the "Jobs" submenu opens the log of the run in progress of that job, else of its last backup, or its history if it has none. Logs are found through the history: the browser sends the ID of a run, never a path.

### Preferences

Edits the other sections of `config.yml` with the same writing rules as jobs; a default setting that is not changed is not added to the file.

| Section | Settings |
|---|---|
| Startup | start with the session; this is the XDG autostart entry `~/.config/autostart/plakar-desktop.desktop`, not a setting of `config.yml` |
| Scheduled backups | disable on battery (off by default), disable on metered connections (on by default); see the [prototype](prototype.md) §7 |
| Notifications | on success, on failure, delay after which a backup is overdue |
| Logs | successful runs kept per job, age and total size kept for runs with errors |
| Plakar UI | delay before an unused `plakar ui` process is stopped, 0 to never stop it |
| Plakar command | binary (checked when it changes), global options, one per line |

Changes apply as soon as they are saved, except the log retention, which is applied after the next run or at the next start.

### Job editor

| Field | Control |
|---|---|
| Label, name | text; an empty name is derived from the label ("Données perso" gives `donnees-perso`); the name is read-only after creation |
| Datastore | list of the stores of the plakar configuration; a missing store that the job references is kept and flagged |
| Folders | text area, one path per line, filled by a native folder chooser or by hand; paths under the home directory are written with `~` |
| Schedule | hourly, daily, weekly or custom cron expression, with the next three runs (default: every day at 12:00) |
| Exclusions | text area, one pattern per line, with buttons that add common patterns (`node_modules/`, `.cache/`…); the order is kept because it matters with `!` patterns |
| Retention | off, or an existing plakar policy and its schedule |
| Advanced | tags, `check`, `catch_up`, `ignore_file` |

A browser does not reveal absolute paths of chosen folders. The chooser is therefore opened by the application through `org.freedesktop.portal.FileChooser` (xdg-desktop-portal, over D-Bus). Manual entry remains available when no portal is present.

Errors are shown next to the fields and the input is kept. On a conflict nothing is saved, the input is kept, and saving again applies it to the current file. The form works without JavaScript, except for the folder chooser, the pattern buttons and the live schedule preview.

### Missing folders

The editor (while typing and after choosing folders) and the job list warn about folders that do not exist. It is only a warning: a job can be saved for a disk that is not connected yet. A file system that does not answer within 500 ms gives no warning and does not block the page.

### Schedule changes

When the schedule of a job changes, or when a job is removed and added again, while the application runs, its occurrences are counted from that moment: a new schedule never triggers an immediate catch-up run. This also applies to changes made by hand and reloaded.

## 6. Delivery plan

| Step | Content | Done when |
|---|---|---|
| 1. Configuration editing (done) | `label`, `enabled`, `config.Read` / `config.Edit`, errors per field | a job can be added, changed and removed in a commented file without damaging it |
| 2. Web server and job list (done) | server, session, security checks, tray and CLI entry points, job list with its actions except edit and duplicate | jobs can be run, disabled and deleted from the browser |
| 3. Job editor (done) | form (new, edit, duplicate), schedule preview, folder chooser, first-launch page | a new user with a store creates a working job without opening the YAML file |
| 4. Run history and logs (done) | history per job and for all jobs, log of each run, log retention that favours errors | the cause of a failed backup can be read from the browser |
| 5. Preferences (done) | `notifications`, `logs`, `ui` and `plakar` sections | every setting of `config.yml` can be changed from the browser |

## 7. Open questions

1. Does the folder chooser portal work on GNOME? It is validated on COSMIC, including selecting several folders.
