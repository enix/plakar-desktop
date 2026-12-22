# AGENTS.md

Guidelines for AI coding agents and contributors working on this repository.

## Project

plakar-desktop is a desktop application (tray icon, cron-like scheduler, notifications) that wraps the [plakar](https://plakar.io) backup CLI for workstations and laptops. The current target is a Linux prototype described in [`docs/specs/prototype.md`](docs/specs/prototype.md). Read that spec before making any design or implementation change.

## Repository conventions

- **Everything in the repository is written in English**: code, identifiers, comments, log and UI strings, documentation, specs, commit messages and PR descriptions.
- **Markdown prose is not hard-wrapped**: one line per paragraph or list item. Tables and code blocks are formatted normally.
- **Specifications live in `docs/specs/`**, one Markdown file per spec (e.g. `docs/specs/prototype.md`). Any significant design decision or behavior change must be reflected in the relevant spec, or in a new one.
- Commit messages follow the Conventional Commits style (`docs: …`, `feat: …`, `fix: …`, `chore: …`).

## Design principles (must be respected)

1. **Maximum compatibility with the plakar CLI.** Anything the app does must be doable and inspectable with the regular `plakar` command, and vice versa.
2. **The user's default plakar configuration is the source of truth** (`$XDG_CONFIG_HOME/plakar` or `~/.config/plakar`: `stores.yml`, `sources.yml`, policies). Never use a private `-configdir` and never duplicate store configuration in the app.
3. **Writes to plakar configuration go through the CLI** (`plakar store add|set|rm`, `plakar source …`, `plakar policy …`), never by editing plakar's YAML files directly. Reading them is fine.
4. **Backends are generic.** Stores are referenced by name (`@name`); the app must not contain backend-specific logic (s3, sftp, …) and relies on plugins already installed by the user. Plugin installation is out of scope for the prototype.
5. **Wrap the `plakar` binary, do not embed kloset** (for the prototype).
6. **App-specific state is kept separate**: configuration in `~/.config/plakar-desktop/`, history and logs in `~/.local/state/plakar-desktop/`, runtime socket in `$XDG_RUNTIME_DIR`.
7. **Browsing and restore use plakar's built-in UI** (`plakar at @store ui -no-spawn`) in the prototype; no custom UI yet.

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

## Tech stack (planned)

- Language: Go, single binary `plakar-desktop`, single process (tray + scheduler).
- Planned layout: `cmd/plakar-desktop` and `internal/{config,plakarcli,scheduler,runner,state,status,tray,notify,uimanager}` — see section 4 of the prototype spec.
- Candidate libraries (to be validated by spikes): `fyne.io/systray`, `github.com/robfig/cron/v3`, `github.com/esiqveland/notify` or `github.com/gen2brain/beeep`, `gopkg.in/yaml.v3`.

## Working on the code

- No code exists yet; build, test and lint commands will be documented here once the Go module is created.
- Never run destructive plakar commands (`rm -apply`, `prune -apply`, `maintenance`) against a real user store while developing or testing; use a throwaway local store (e.g. `plakar at /tmp/test-store create`).
- Never commit secrets (passphrases, S3 keys, `stores.yml` contents, tokens).
