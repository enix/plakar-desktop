# Spec — phase 1: job configuration UI

- Status: in progress (steps 1 and 2 implemented; pages not yet reviewed in a desktop browser)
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
| Scope | jobs only; run history and preferences come afterwards | smaller first usable version |

### Out of scope

- Creating or changing stores, sources and policies.
- Run history browser and editing of the application preferences (`notifications`, `ui`, `plakar`): next iteration.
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

After a successful edit the application reloads its configuration, as "Reload configuration" does. A run in progress finishes with the settings it started with.

## 4. Web server

- Runs inside the existing process, listening on `127.0.0.1` on a free port. It is started when the UI is first opened. The IPC Unix socket is not usable from a browser and remains dedicated to the CLI.
- Opening the UI uses a URL with a single-use random token (valid 5 minutes), exchanged for a session cookie (`HttpOnly`, `SameSite=Strict`) and removed from the address bar by a redirect. A session ends after 12 hours without a request, or when the application stops.
- Every request must carry the session cookie and a `Host` header equal to the listening address (protection against DNS rebinding). Requests that change something must also carry a matching `Origin` and a CSRF token.
- A strict `Content-Security-Policy` is set; no resource is loaded from the network.
- Pages are rendered with `html/template`, with assets embedded in the binary and a small amount of plain JavaScript; no Node toolchain.
- Store locations and options may contain credentials: only store names are sent to the browser.
- Known limit: browsers send cookies to every port of a host, so another web server running on `127.0.0.1` and visited with the same browser could read the session cookie.

Entry points: "Configure…" and "New job…" in the tray, and `plakar-desktop configure`, which asks the running instance for an address and opens it (`-print-url` prints it instead). "New job…" comes with the editor.

## 5. Screens

### Jobs

One row per job: label, store, state, last success, next run. Actions: back up now, edit, duplicate, enable / disable, delete. Datastores are listed below, read-only, with the jobs using them and an "Open in Plakar UI" button.

The list shows the content of the file, combined with the status of the loaded jobs. When the file was changed by hand and not reloaded, or is invalid, the page says so and offers to reload it. The state is refreshed every 5 seconds.

Without any store, the page explains how to create one with `plakar store add` and `plakar at @name create`, and offers to check again.

### Job editor

| Field | Control |
|---|---|
| Label, name | text; the name is read-only after creation |
| Datastore | list of the stores of the plakar configuration; a missing store that the job references is kept and flagged |
| Folders | list, with a native folder chooser and manual entry |
| Schedule | hourly, daily, weekly or custom cron expression, with the next three runs |
| Exclusions | common patterns as checkboxes (`node_modules/`, `.cache/`…) and free text, one pattern per line |
| Retention | off, or an existing plakar policy and its schedule |
| Advanced | tags, `check`, `catch_up`, `ignore_file` |

A browser does not reveal absolute paths of chosen folders. The chooser is therefore opened by the application through `org.freedesktop.portal.FileChooser` (xdg-desktop-portal, over D-Bus). Manual entry remains available when no portal is present.

## 6. Delivery plan

| Step | Content | Done when |
|---|---|---|
| 1. Configuration editing (done) | `label`, `enabled`, `config.Read` / `config.Edit`, errors per field | a job can be added, changed and removed in a commented file without damaging it |
| 2. Web server and job list (done) | server, session, security checks, tray and CLI entry points, job list with its actions except edit and duplicate | jobs can be run, disabled and deleted from the browser |
| 3. Job editor | form (new, edit, duplicate), schedule preview, folder chooser, first-launch page | a new user with a store creates a working job without opening the YAML file |

## 7. Open questions

1. Does the folder chooser portal work, including selecting several folders, on COSMIC and GNOME? To be validated on a real desktop during step 3.
2. When a schedule is changed, the last scheduled time of the job is kept: if the new schedule has an occurrence between that time and now, one catch-up backup runs right after saving. Keep this, or count from the change?
