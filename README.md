# prw

Watch a GitHub pull request from a shell or coding agent. One attached process
polls GitHub, streams JSON lines and exits when you need to act.

## Start here

Install with [Homebrew](https://brew.sh) on macOS or Linux. The formula
downloads the release binary for your platform. You don't need Go.

```sh
brew install darron/tap/prw
prw version
```

Use `brew upgrade darron/tap/prw` to update. You can also
[download a release or build from source](#other-installation-options).

## Watch a pull request

```sh
prw watch --repo owner/repo --pr 42 --until merged --timeout 30m
```

Replace `owner/repo` and `42` with your PR. Use `--url` for a pasted link, or
omit `--repo` inside a checkout where `gh repo view` can identify the repository.

```sh
prw watch --url https://github.com/owner/repo/pull/42 --until event
prw comments --repo owner/repo --pr 42 --json
prw watch --repo owner/repo --pr 42 --until release --workflow release.yml --timeout 1h
```

By default, prw tries `GH_TOKEN`, `GITHUB_TOKEN`, then the existing GitHub CLI
login. Anonymous access is the fallback for public repositories. Use
`--auth gh` to require the saved github.com login, `--auth token` to require an
environment token or `--auth none` for anonymous reads. GitHub access is
read-only. Authenticated requests are recommended for sustained watches.

## Run the shared watcher at login

A standalone watch works immediately. To share GitHub clients across watches
and start the daemon at login, run these commands as your normal user.

```sh
brew services start prw
prw daemon status --json
prw ps
```

Use `brew services restart prw` after upgrading and `brew services stop prw`
to disable startup. If you installed the binary directly, use
`prw daemon install` for a macOS LaunchAgent or Linux systemd user service.
Choose one service manager. [See lifecycle commands and paths](docs/integrations.md).

## What wakes the caller

| Exit | Meaning |
| --- | --- |
| 0 | Goal reached, or a progress event arrived in event mode |
| 3 | Blocker, closed PR or failed release build |
| 8 | Original watch deadline expired |
| 130 | Interrupted by SIGINT or SIGTERM |
| 1 | Runtime error, including failed output or an API access error |
| 2 | Invalid arguments or configuration |

The default goal is `merged`. New human comments, inline feedback, changes
requested, conflicts and failed checks on the current head can stop a watch.
Drafts and block labels also stop merge and release watches. Use
`--allow-draft`, `--block-labels=` or `--no-checks` to override those policies.

Approvals, head changes, author comments and configured bot comments are
progress. `--until event` stops on the first new event. Use `--follow` with
`merged` or `release` to keep going through recoverable blockers. Closing
without merging or a failed release build always ends the watch.

**Release mode defaults to tag only.** Supply a workflow filename or numeric
ID to require a successful Actions build. The tag must point to the exact
merge commit. A later release that merely contains the commit does not qualify.

Stdout carries only JSONL during a watch. Status and the final URL go to
stderr. A typical line looks like this.

```json
{"repo":"owner/repo","pr":42,"type":"comment","ts":"2026-12-23T16:00:00Z","url":"https://github.com/owner/repo/pull/42#issuecomment-123","id":"comment:123","author":"sam","body":"Please add a test.","blocker":true}
```

## Configure a repository

Save optional YAML at `$XDG_CONFIG_HOME/prw/config.yaml` (normally
`~/.config/prw/config.yaml`).

```yaml
repo: owner/repo
timeout: 30m
interval: 30s
comment_interval: 1m
block_labels: [do-not-merge]
repos:
  owner/repo:
    workflow: release.yml
    tag_prefix: v
    block_labels: [do-not-merge, hold]
    bots: ["github-actions[bot]", "dependabot[bot]", "graphite-app[bot]"]
    graphite: false
```

Flags override `PRW_*` environment variables, then repository settings,
top-level settings and built-in defaults. Replace flag hyphens with underscores
in YAML and uppercase the key for the environment, as in `PRW_NO_CHECKS=true`.
Lists replace prior lists. Use `[]` to clear one in YAML. Inspect the resolved
settings without starting a watch or printing credentials.

```sh
prw config show --pr 42 --no-checks=false
prw comments --pr 42 --since 2026-12-01T00:00:00Z --author sam,lee --exclude-author ci
```

## Other installation options

### Download a release

Download the archive for your platform from [GitHub Releases](https://github.com/darron/prw/releases/latest).
Choose `darwin` for macOS or `linux` for Linux, then `arm64` for Apple Silicon
or ARM64 Linux and `amd64` for Intel or AMD x86-64. Verify the archive with
its companion checksum before extracting it. For example, on Apple Silicon
with both files in the current directory, run

```sh
shasum -a 256 -c prw_0.1.0_darwin_arm64.tar.gz.sha256
tar -xzf prw_0.1.0_darwin_arm64.tar.gz
./prw version
```

Use `./prw` in the examples above or move the executable to a directory on your `PATH`.

### Build from source

To build from this checkout, use Go 1.26 or newer on macOS or Linux.

```sh
make build
./bin/prw version
```

Use `./bin/prw` in the examples above.

## Further reading

- [Agent integration and replay](docs/agents.md)
- [Event policy, polling and release matching](docs/behavior.md)
- [Optional daemon and Graphite plugin](docs/integrations.md)
- [Go example](examples/watch/main.go) and [development checks](docs/testing.md)
- [Changelog](CHANGELOG.md) and [MIT license](LICENSE)
