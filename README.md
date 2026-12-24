# plakar-desktop

Scheduled [plakar](https://plakar.io) backups for Linux workstations and laptops, with a tray icon, notifications and a configuration UI.

plakar-desktop runs the `plakar` command you already have, with its regular configuration: everything it does can also be done and inspected from the command line.

## Features

- **Scheduled backups**: hourly, daily, weekly or with a cron expression. Runs missed while the computer was off or asleep are caught up.
- **Made for laptops**: scheduled runs can wait while on battery or on a metered connection, and can be paused from the tray.
- **Status at a glance**: the tray icon shows the state of the last backups, and notifications report failures and overdue backups.
- **Configuration in the browser**: jobs, run history, logs and preferences, served on the local machine only.
- **Retention**: plakar policies are applied to each job on their own schedule.
- **Browse and restore**: any datastore can be opened in plakar's own web UI from the tray.
- **Any plakar backend**: local disk, S3, SFTP… whatever your plakar installation supports.

## Requirements

- Linux with a system tray that supports StatusNotifierItem, such as COSMIC or KDE Plasma. GNOME needs the "AppIndicator and KStatusNotifierItem Support" extension.
- [plakar](https://www.plakar.io/docs/) 1.1.8 or later in `PATH`, with the integrations your datastores need.

plakar-desktop has been validated on COSMIC. It has not been tested on GNOME yet.

## Installation

Download a file from the [releases page](https://github.com/enix/plakar-desktop/releases), for x86-64 (`amd64`, `x86_64`) or ARM (`arm64`, `aarch64`):

- **Debian, Ubuntu, Pop!_OS**: `sudo apt install ./plakar-desktop_<version>_amd64.deb`
- **Fedora**: `sudo dnf install ./plakar-desktop-<version>.x86_64.rpm`
- **openSUSE**: `sudo zypper install ./plakar-desktop-<version>.x86_64.rpm`
- **Other distributions**: `install -D plakar-desktop-linux-amd64 ~/.local/bin/plakar-desktop`

The packages are not signed. To check the downloaded files, get `SHA256SUMS` from the same release and run `sha256sum --ignore-missing -c SHA256SUMS`.

## Getting started

1. Create a datastore with plakar, including a way to get its passphrase without a prompt:

   ```sh
   plakar store add mystore location=fs:///mnt/backup passphrase_cmd="secret-tool lookup plakar mystore"
   plakar at @mystore create
   ```

2. Start plakar-desktop from the applications menu, or with `plakar-desktop run -open`. The configuration UI opens in the browser.

3. Choose "New job", then select the folders to back up, the datastore and the schedule. "Back up now" runs the job without waiting for its schedule.

4. To start plakar-desktop with your session, enable it in the preferences.

To delete old snapshots automatically, create a policy with plakar and select it in the settings of the job:

```sh
plakar policy add standard days=7 per-day=1 weeks=4 per-week=1
```

## Command line

| Command | Action |
|---|---|
| `plakar-desktop run` | start the application (default command); `-open` also opens the configuration UI, `-no-tray` runs without a tray icon |
| `plakar-desktop configure` | open the configuration UI of the running application |
| `plakar-desktop status` | show the state of the jobs; `-json` for scripts |
| `plakar-desktop backup-now [job]` | back up one job, or all enabled jobs |
| `plakar-desktop reload` | apply changes made by hand to the configuration file |
| `plakar-desktop install-autostart` | start with the session |
| `plakar-desktop version` | show the version |

## Configuration file

The configuration UI edits `~/.config/plakar-desktop/config.yml`, which can also be changed by hand. Comments are kept. An example is created on first start.

```yaml
version: 1
notifications:
  stale_after: 72h            # warn when no backup succeeded for this long
jobs:
  - name: home                # identifies the snapshots: do not change it afterwards
    label: Home folder
    store: "@mystore"
    paths: [~/Documents, ~/Pictures]
    ignore: [node_modules/, .cache/]
    schedule: "0 12 * * *"    # every day at 12:00
    retention:
      policy: standard        # a plakar policy
      schedule: "30 12 * * 0" # every Sunday at 12:30
```

The history and the logs are in `~/.local/state/plakar-desktop/`.

## Building from source

Go is required, see [`go.mod`](go.mod) for the version.

```sh
git clone https://github.com/enix/plakar-desktop.git
cd plakar-desktop
make build    # bin/plakar-desktop
make test
```

## Contributing

Bug reports and pull requests are welcome on [GitHub](https://github.com/enix/plakar-desktop/issues). Read [`AGENTS.md`](AGENTS.md) for the conventions of the project, and [`docs/specs/`](docs/specs/) for its design.

## License

ISC, see [LICENSE](LICENSE). plakar and its logo belong to [PlakarKorp](https://github.com/PlakarKorp/plakar).
