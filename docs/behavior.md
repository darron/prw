# Watch behavior

## Polling

The client reads github.com through its [REST API](https://docs.github.com/en/rest).
It polls the PR, formal reviews and latest check runs every 30 seconds.
Conversation and inline comments have a separate 60-second cadence. Polls are
serial within one watch. An API delay can postpone another stream. A single
deadline covers polling, rate-limit waits, reconnection and the release phase.

Pages carry their own ETag, body and next link. A 304 reuses all three.
Each client caches up to 256 pages and 32 MiB of bodies for one credential.
Responses over 16 MiB per page, pagination loops and off-origin next links
fail the request. Redirects are refused. Update the repository name after a
transfer. Network errors and server failures back off exponentially for up to
four retries. Rate limits use Retry-After, the primary reset time or increasing
minute delays. See [GitHub's conditional request guidance](https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api#use-conditional-requests).

## Events and replay

Each record includes `repo`, `pr`, `type`, `ts` and `url`. The timestamp uses
source time where available and observation time otherwise. Optional fields
include `id`, `state`, `author`, `head_sha`, `merge_sha`, `name`, `path`, `line`,
`body`, `tag`, `workflow`, `attempt` and `queue`. An omitted `blocker` means false.

| Event | Policy |
| --- | --- |
| `comment`, `inline` | Human feedback blocks. Author and configured bot comments are progress. |
| `review` | Current changes requested and substantive human COMMENTED reviews block. Approval and dismissal are progress. |
| `head_changed` | Progress. The next check query uses this head. |
| `draft`, `block_label` | Block merge and release goals unless overridden. |
| `conflict`, `check_failed` | Block. Unknown mergeability is pending. |
| `closed` | Terminal failure. |
| `merged` | Success or transition to the release phase. |
| `tag_created`, `tag_ready` | Matching tag observed, then explicit success for tag-only mode. |
| `release_succeeded`, `release_failed` | Terminal workflow result. |
| `timeout` | The deadline expired. Cancellation is signalled by exit code 130. |

A fresh watch baselines existing discussion separately for each stream before
evaluating startup policy. It still surfaces outstanding change requests,
failed checks and current PR conditions. A later approval or dismissal by the
same reviewer supersedes an older change request. Pending reviews and empty
COMMENTED shells are excluded. `comments` returns a chronological JSON array
with `--json` and supports an inclusive RFC3339 creation cutoff.

Discussion IDs are scoped by stream. A change in review state, update time
or body produces a new event. Check failures are keyed by head SHA and run
ID. The latest runs with failure, timed_out, action_required, cancelled,
startup_failure or stale conclusions block. Branch protection rules are not
queried. A new watch re-evaluates draft, label and conflict conditions.
Previously delivered reviews and checks stay acknowledged until changed,
expired or reset.

The CLI keeps replay markers under `$XDG_STATE_HOME/prw/cursors` (normally
`~/.local/state/prw/cursors`). They expire after 72 hours without a write.
A subscriber's successful writes merge under a file lock and replace the file
atomically. Watchers retain their own in-memory views. Choose different
`--subscriber` names when each caller needs independent re-arm history.
Merge and closure clear the saved cursor for that subscriber.

Delivery is best effort. A crash between stdout and storage can duplicate an
event. A failed first read cannot establish a baseline for that stream.
Polling can miss changes that appear and disappear between requests.

## Release matching

After merge, PR polling stops. The first tag in GitHub's repository tag order
that starts with `--tag-prefix` (default `v`) and points to the exact merge
commit wins. The tags endpoint supplies the target commit for lightweight and
annotated tags. Tag discovery may include a tag created before the watch.

For a configured workflow, prw queries the [workflow-specific runs endpoint](https://docs.github.com/en/rest/actions/workflow-runs#list-workflow-runs-for-a-workflow).
The numeric workflow ID or workflow path, head SHA and head branch equal to
the tag name must match. Display names are ignored. A workflow triggered on
the default branch may never match. GitHub's run fields cannot distinguish a
same-named branch and tag pointing to the same commit.

The newest qualifying run ID wins, then the greatest attempt number. A pending
rerun keeps the watch open. A completed non-success is terminal even under
`--follow`. Re-arm to observe a subsequent rerun. The watch checks workflow
conclusion only. It does not inspect release assets.
