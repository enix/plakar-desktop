# plakar-desktop

A desktop application (tray icon, scheduling, notifications) for using [plakar](https://plakar.io) backups on a workstation or laptop, while staying fully compatible with the `plakar` CLI and its default configuration.

## Status

Early prototype stage: the specification is written, the implementation has not started yet. See the [prototype spec](docs/specs/prototype.md).

## How it works (prototype)

- Backup stores are configured with the regular plakar CLI (`plakar store add …`, `plakar pkg add …`); plakar-desktop reuses them by name (`@store`).
- Backup jobs and their cron-like schedules are defined in `~/.config/plakar-desktop/config.yml`.
- plakar-desktop runs the installed `plakar` binary on schedule, keeps a run history and shows the status of the last backup in the system tray, with desktop notifications on failure or when backups are overdue.
- Browsing and restoring snapshots is done through plakar's built-in web UI (`plakar ui`), opened from the tray.

## Requirements

- Linux desktop with a StatusNotifierItem-compatible tray (KDE, or GNOME with the AppIndicator extension)
- plakar ≥ v1.1.8 in `PATH`, with the required backend plugins installed

## Documentation

- Specifications live in [`docs/specs/`](docs/specs/):
  - [Prototype](docs/specs/prototype.md)
- Contributor and AI agent guidelines: [`AGENTS.md`](AGENTS.md)

## License

ISC — see [LICENSE](LICENSE), same license as plakar.
