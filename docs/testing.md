# Development checks

Use Go 1.26 or newer, golangci-lint v2, Python 3 and Ruby. Make and Task
expose the same commands. Run `task --list` for the full list.

```sh
make check
make race
make fuzz
make vuln
actionlint
actionlint packaging/homebrew/update-prw.yml
```

`make check` runs Go tests, vet, formatting checks, lint, release helper tests,
the Go example build and a local CLI smoke test. `make fuzz-sustained` runs
the URL parser for 45 seconds by default. `make fmt` writes formatting changes.

Tests use local HTTP fixtures, actual Unix sockets, temporary XDG directories
and concurrent file writes. Normal Go tests require no GitHub credentials.
The optional command below uses the public GitHub API and an existing
annotated tag with a known pair of workflow results. It can fail if upstream
removes runs, changes tags or reruns the workflow.

```sh
go test -tags live -count=1 -run TestLiveAnnotatedTagAndWorkflow .
```

To test an attached watch manually, start `bin/prw daemon`, watch a draft
pull request in a second terminal and use `bin/prw ps --json` while it runs.
Verify the draft event on stdout, exit 3 and removal from the watch list.
Use a separate `XDG_STATE_HOME` for a clean replay test.

### Service checks

Run `make smoke-launchd` or `task smoke-launchd` from a logged-in macOS GUI
session. The test builds a temporary executable with a unique job label
and separate home, state and runtime directories. It installs the test
LaunchAgent, checks idempotence, restarts the daemon, kills only the matching
test PID to check automatic recovery, verifies a path change and removes
the job. The ordinary test suite uses simulated supervisor commands. It
also checks the generated Linux unit with `systemd-analyze verify` when
that tool is installed.

## Validation on 2026-12-23

Local macOS arm64 checks covered Go 1.26.9 and 1.27.5, race detection,
lint, vet, bounded fuzzing, workflow syntax and release helpers. The
development CLI read a merged PR and its reviews, surfaced a draft through
the daemon, and matched an exact tag on a merged release PR. The optional
live test also distinguished successful and failed Actions runs for a public
annotated tag. An isolated clean Git checkout produced all four archives,
verified all checksums and ran the native macOS executable.

The macOS launchd smoke test verified installation, repeated startup, restart,
crash recovery, stop, upgrade, private logs and removal. Homebrew rendered
both service formats from a generated formula. The Linux arm64 binary ran
in Debian and the unit passed systemd syntax verification.

These results do not cover hosted CI, public distribution, installation
from the tap, a real Graphite queue or a live systemd user session.
