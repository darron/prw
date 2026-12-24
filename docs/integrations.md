# Optional integrations

## Shared daemon

### Homebrew

A watch can run without a daemon. To start one at login, use Homebrew as
your normal user. If you already used the native installer, run
`prw daemon uninstall` before starting the Homebrew service. Use only one
manager per socket.

```sh
brew install darron/tap/prw
brew services start prw
prw daemon status --json
prw ps --json
```

Look for `"running":true` and `"manager":"homebrew"`. The `installed` field
only tracks the native service definition and can be false here.

To upgrade a running service, run `brew upgrade darron/tap/prw` followed by
`brew services restart prw`. Use `brew services stop prw` to disable startup
or before switching to the native installer.

### Native installation

Use the native installer for downloaded or source-built executables, or
for custom state, runtime or queue directories. Homebrew uses its stable
opt path and the service manager's environment.

From a logged-in terminal, run `prw daemon install` as your normal user.
Use `./bin/prw` in place of `prw` if you built from source. The installer
detects the executable path, writes a per-user service definition, starts it
immediately and waits up to ten seconds for a local health response.
It does not require GitHub credentials or make an API request.

| Command | Effect |
| --- | --- |
| `prw daemon install` | Enable login startup, update the definition if needed and verify health. |
| `prw daemon status` | Show the managed file, socket, log and live process details. |
| `prw daemon status --json` | Read `installed`, `running`, `manager`, `pid`, `version`, `watches` and paths. |
| `prw daemon stop` | Stop the service for this session. The next login can start it again. |
| `prw daemon start` | Start a previously installed service. |
| `prw daemon restart` | Restart the service and wait for its socket. |
| `prw daemon logs` | Show the last 50 lifecycle messages. Use `-n 100 -f` to follow. |
| `prw daemon uninstall` | Stop and remove the generated service. Keep settings, logs and replay cursors. |
| `prw daemon` or `prw daemon run` | Run in the foreground until interrupted. |
| `prw ps --json` | List live watches without querying GitHub. |

For scripts, check the `running` field in the status response. A successful
status query can report a stopped daemon. The `installed` field refers to
the native definition managed by prw. A foreground or Homebrew daemon can
be running without this file.

On macOS, the LaunchAgent lives at
`~/Library/LaunchAgents/com.github.darron.prw.plist` and runs in the GUI
login session. On Linux the unit lives at
`$XDG_CONFIG_HOME/systemd/user/prw.service` (normally
`~/.config/systemd/user/prw.service`). It requires a working
`systemctl --user` session. Both managers restart the process after a crash.

### Native upgrades and diagnostics

Keep the executable at a stable path. The installer preserves a symlink
when it identifies the running binary. Repeat `prw daemon install` after
upgrading or moving prw. A change in the executable digest, path or recorded
environment triggers a reload. Repeating the command with the same healthy
configuration leaves active watches connected. If startup fails, prw tries
to restore the previous service definition and running state. It cannot
restore a binary you replaced on disk.

The installer records only the state and runtime directories and the
optional absolute `PRW_GRAPHITE_DIR`. Use the same directories in your
calling shells. If a manually installed or edited plist or unit already
occupies the destination, prw refuses to overwrite or delete it. Stop the
manual job and move that file aside before switching to managed installation.

Managed runs append UTC startup, shutdown and startup failure messages to
`$XDG_STATE_HOME/prw/daemon.log` (normally `~/.local/state/prw/daemon.log`).
The log has mode 0600. At startup, a log of at least 1 MiB rotates to
`daemon.log.1`. Foreground runs report to stderr. If the program cannot
start at all, inspect `launchctl print "gui/$(id -u)/com.github.darron.prw"`
or `systemctl --user status prw.service`.

### Connection and replay

The daemon holds live watch summaries in memory. Keep each watch attached.
Closing the watch cancels its server-side work.

The CLI connects to `$XDG_RUNTIME_DIR/prw/daemon.sock`, falling back to the
prw state directory when the runtime directory is unset. The socket has mode
0600 and its directory must be private to the user. The CLI passes the GitHub
credential over this local socket. Use `--local` to keep it in the CLI.
The daemon retains up to eight credential-specific GitHub clients for reuse.
Restart it after rotating credentials if you want to discard cached responses
and tokens immediately.

The local HTTP protocol provides `POST /v1/watch` with newline-delimited
status, event and result frames, `GET /v1/ps` and `GET /v1/health`. The CLI owns the replay
file. If the daemon is unavailable at startup the CLI watches locally.
After a stream breaks it tries to reconnect for five seconds with its
acknowledged markers, then resumes locally under the original deadline.

## Graphite

Enable `--graphite` or set `graphite: true` for one repository.
The bundled [Go plugin](../plugins/graphite/graphite.go) recognizes English
[Graphite queue notifications](https://graphite.com/docs/graphite-merge-queue)
from `graphite-app[bot]` in the existing GitHub conversation feed. This is a
best-effort parser. Wording can change. It reports `graphite_queued`,
`graphite_failed` (including explicit removal) or `graphite_merged`. Only
GitHub PR state establishes an actual merge. The plugin has no browser or
Graphite login dependency.

For queue metrics, supply a trusted exporter of authorized data. Set
`PRW_GRAPHITE_DIR` in the process doing the polling (the daemon when attached,
or the CLI with `--local`). This selects snapshot mode instead of parsing bot
comments. Atomically replace `$PRW_GRAPHITE_DIR/owner/repo.json` with a current
UTC timestamp and PRs in queue order.

```json
{
  "ts": "2026-12-23T16:00:00Z",
  "paused": false,
  "items": [{"pr": 41, "eta": "2m"}, {"pr": 42, "eta": "5m"}],
  "failed": [43]
}
```

The plugin coalesces concurrent repository reads and caches successful
snapshots for 45 seconds. Files older than five minutes are rejected on read.
Missing or malformed data is advisory. Queue position, depth and pause changes
emit events. ETA changes alone stay quiet. Disappearance from a valid snapshot
produces `graphite_absent` after a previous observation. It does not prove
failure. An entry that appears and disappears between samples can be missed.

`graphite_failed` blocks by default. Set `block_signals: []` for advisory
signals only. Go callers can supply a `graphite.Source` or implement
`prw.Provider` for another read-only integration. Each provider owns its
authorization, sampling and caching. Honor the context, use stable IDs and
return an observation's meaningful state separately from volatile details.
