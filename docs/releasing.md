# Release and Homebrew setup

The release target is `darron/prw` and the binary formula belongs to
`darron/homebrew-tap`. No release is created by a build, a push or a tag
alone.

Private repositories skip automatic and manual tap dispatch. After making
the repository public and completing the tap setup, run **Update Homebrew
after release** from main with the existing stable tag. No rebuild is needed.

## One-time setup

1. Check `git rev-parse --show-object-format`. Create the GitHub repository
   with the [same object format](https://docs.github.com/en/get-started/using-git/pushing-commits-to-a-remote-repository#dealing-with-hash-algorithm-mismatch-errors).
   Release metadata supports full 40- and 64-character Git object IDs.
2. Put the tap-side workflow and its helpers on the tap's main branch.
   From the prw checkout, prepare a change in an adjacent tap checkout.

   ```sh
   mkdir -p ../homebrew-tap/.github/prw ../homebrew-tap/.github/workflows
   cp packaging/homebrew/update-prw.yml ../homebrew-tap/.github/workflows/
   cp scripts/release_artifacts.py scripts/update_homebrew.py scripts/test_update_homebrew.py ../homebrew-tap/.github/prw/
   ```

   Review and merge those files separately. The dedicated helper directory
   leaves other formula workflows alone. Sync it when these scripts change.
   The first successful run creates `Formula/prw.rb`.
3. Allow the tap's GitHub Actions workflow to update its main branch.
   Configure `HOMEBREW_TAP_TOKEN` in the prw repository with a fine-grained
   token scoped to `darron/homebrew-tap` with Actions read and write. The
   prw workflow only dispatches the tap workflow. The tap uses its own
   job-scoped write token for publication.

## Publish a version

- Set `Version` in `types.go`, date the changelog entry, run `make check race`
  and confirm hosted CI passes for the intended revision.
- Tag that commit with a matching stable `vMAJOR.MINOR.PATCH` version. Publish
  a GitHub release with a short summary. Leave the release open for asset
  uploads. Drafts and prereleases are skipped.
- Watch **Publish release binaries**. It checks out the resolved revision,
  builds the CLI for Linux and macOS on amd64 and arm64, verifies metadata
  and checksums, and runs native Linux and macOS smoke tests. A separate
  job uploads the four archives, four individual checksum files and
  `SHA256SUMS`. The release executable never runs in the write job.
- Watch **Update prw** in the tap. A dispatch acknowledgement only confirms
  delivery of the request. The tap checks the downloaded bundle, generates
  and tests the formula, compares the installed executable with the archive
  and publishes the validated formula from a separate job.

Verify a fresh download with `shasum -a 256 --check SHA256SUMS` in the
download directory. Checksums detect changes relative to the manifest and
are not independent signatures. Verify the installed build with
`brew install darron/tap/prw`, `brew test darron/tap/prw` and `prw version`.
Compare the version, full revision and clean state to the released commit.
In a clean login session, check `brew services start prw`, verify
`prw daemon status --json` reports a running Homebrew process, then run
`brew services stop prw`.

## Recovery

Run **Publish release binaries** manually from main with the published tag
to backfill missing files. Identical files are skipped. Conflicting files
or a moved tag fail publication. Manual backfill requires selecting
`update_homebrew` to dispatch the tap. Retry just the tap with **Update
Homebrew after release**. Downgrades and altered same-version formulas are
refused. Use a new version when the executable changes.
