# plakar-desktop

A desktop application (tray icon, scheduling, notifications) for using [plakar](https://plakar.io) backups on a workstation or laptop, while staying fully compatible with the `plakar` CLI and its default configuration.

## Status

Prototype for Linux with a job configuration UI (phase 1), validated on the COSMIC desktop; not tested on GNOME yet. See the [prototype](docs/specs/prototype.md) and [phase 1](docs/specs/phase1-job-ui.md) specs.

## How it works (prototype)

- Backup stores are configured with the regular plakar CLI (`plakar store add …`, `plakar pkg add …`); plakar-desktop reuses them by name (`@store`).
- Backup jobs and their cron-like schedules are defined in `~/.config/plakar-desktop/config.yml`.
- plakar-desktop runs the installed `plakar` binary on schedule, keeps a run history and shows the status of the last backup in the system tray, with desktop notifications on failure or when backups are overdue.
- Browsing and restoring snapshots is done through plakar's built-in web UI (`plakar ui`), opened from the tray's "Datastores" menu (one entry per store).

## Requirements

- Linux desktop with a StatusNotifierItem-compatible tray (KDE, or GNOME with the AppIndicator extension)
- plakar ≥ v1.1.8 in `PATH`, with the required backend plugins installed

## Install

Download a file from the [releases page](https://github.com/enix/plakar-desktop/releases), for x86-64 (`amd64`, `x86_64`) or ARM (`arm64`, `aarch64`):

- **Debian, Ubuntu, Pop!_OS**: `sudo apt install ./plakar-desktop_<version>_amd64.deb`
- **Fedora, openSUSE**: `sudo dnf install ./plakar-desktop-<version>.x86_64.rpm` (or `zypper install`)
- **Other distributions**: `plakar-desktop-linux-amd64` is a static binary; `install -D plakar-desktop-linux-amd64 ~/.local/bin/plakar-desktop`

The packages add plakar-desktop to the applications menu. They are not signed: check the files with `sha256sum --ignore-missing -c SHA256SUMS`. To start it with the session, use the preferences.

## Build

Requires Go (see `go.mod` for the version).

```sh
make build        # produces bin/plakar-desktop
make test         # unit tests + integration tests against the real plakar binary, if installed
make lint
make dist VERSION=v0.1.0   # static binaries, deb and rpm in dist/
```

## Usage

1. Configure a store with the plakar CLI, including a way to get its passphrase without a prompt (`passphrase_cmd`, `passphrase`, or `PLAKAR_PASSPHRASE` in the session environment):

   ```sh
   plakar store add mystore location=fs:///mnt/backup passphrase_cmd="secret-tool lookup plakar mystore"
   plakar at @mystore create
   ```

2. Start the application and choose "New job…" in the tray menu, or edit `~/.config/plakar-desktop/config.yml` by hand (an example is created on first start):

   ```yaml
   version: 1
   notifications:
     stale_after: 72h
   jobs:
     - name: home
       store: "@mystore"
       paths: [~/Documents]
       ignore: [node_modules/, .cache/]
       schedule: "0 * * * *"
       retention:
         policy: weekly          # created with: plakar policy add weekly; plakar policy set weekly ...
         schedule: "30 12 * * 0"
   ```

3. Run it and use the tray menu ("Reload configuration" after editing the file):

   ```sh
   bin/plakar-desktop run              # tray + scheduler
   bin/plakar-desktop install-autostart   # start with the session (also in the preferences)
   bin/plakar-desktop configure        # jobs, history, logs and preferences in the browser (also "Configure…" in the tray)
   bin/plakar-desktop status           # from another terminal
   bin/plakar-desktop backup-now home
   ```

On GNOME, the tray icon requires the "AppIndicator and KStatusNotifierItem Support" extension. `run -no-tray` runs the scheduler and notifications without an icon.

## Release

In GitHub, open Actions → Release → "Run workflow" on `main`. [cocogitto](https://docs.cocogitto.io) computes the version and the release notes from the commit messages since the last version:

| Commits | Next version after `v0.2.3` | after `v1.2.3` |
|---|---|---|
| `fix: …` | `v0.2.4` | `v1.2.4` |
| `feat: …` | `v0.3.0` | `v1.3.0` |
| breaking change (`feat!: …` or a `BREAKING CHANGE:` footer) | `v0.3.0` | `v2.0.0` |
| only other types (`docs`, `chore`, …) | nothing to release | nothing to release |

Options: a pre-release (`v0.3.0-rc.1`, then `-rc.2`, …), a draft to review before publishing, or a version chosen by hand, which is the only way to reach `1.0.0`. The workflow runs the tests, builds the files and installs the packages on Debian and Fedora before it creates the tag and the release.

With `cog` installed, `packaging/release.sh next` shows the next version, and `packaging/release.sh notes <version>` its notes.

## Documentation

- Specifications live in [`docs/specs/`](docs/specs/):
  - [Prototype](docs/specs/prototype.md)
  - [Phase 1: job configuration UI](docs/specs/phase1-job-ui.md)
- Contributor and AI agent guidelines: [`AGENTS.md`](AGENTS.md)

## License

ISC — see [LICENSE](LICENSE), same license as plakar.
