# Changelog

## Unreleased

- Put Homebrew first in installation guides and CLI service examples.

## v0.1.0 — 2026-12-23

- Add the Go watcher and `prw` CLI for single-PR event, merge and release goals.
- Combine reviews and comments, preserve inline locations and resume delivered
  events across bounded watches.
- Add optional Unix socket sharing, live watch summaries and an opt-in
  Graphite queue plugin.
- Manage launchd and systemd user services with `prw daemon`, including
  startup checks, upgrades, status, private logs and removal. Support
  `brew services` through the release formula.
- Add native Go and release tooling tests, CI, four-platform release archives,
  SHA256 checksums and a Homebrew tap workflow.
