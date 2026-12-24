// Package prw watches one GitHub pull request at a time. Clients can be
// shared across watches. Each watch owns its state and runs until its
// goal, a blocker, an error, or cancellation by its caller.
package prw

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const Version = "0.1.0"

// Target identifies one PR on github.com.
type Target struct {
	Repo string `json:"repo"`
	PR   int    `json:"pr"`
}

func (t Target) URL() string  { return fmt.Sprintf("https://github.com/%s/pull/%d", t.Repo, t.PR) }
func (t Target) path() string { return fmt.Sprintf("/repos/%s/pulls/%d", t.Repo, t.PR) }

var repoPattern = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`)
var workflowPattern = regexp.MustCompile(`^([1-9][0-9]*|[a-zA-Z0-9_.-]+\.ya?ml)$`)

func (t Target) Validate() error {
	if !repoPattern.MatchString(t.Repo) || strings.HasSuffix(t.Repo, "/.") || strings.HasSuffix(t.Repo, "/..") || t.PR < 1 {
		return errors.New("expected --repo owner/repo and a positive --pr, or --url")
	}
	return nil
}

// Options sets policy and polling cadence. Use Defaults for typical values.
type Options struct {
	Target
	Until           string        `json:"until"`
	Interval        time.Duration `json:"interval"`
	CommentInterval time.Duration `json:"comment_interval"`
	Follow          bool          `json:"follow"`
	AllowDraft      bool          `json:"allow_draft"`
	NoChecks        bool          `json:"no_checks"`
	BlockLabels     []string      `json:"block_labels"`
	Bots            []string      `json:"bots"`
	TagPrefix       string        `json:"tag_prefix"`
	Workflow        string        `json:"workflow"`
	BlockSignals    []string      `json:"block_signals"`
}

func Defaults(t Target) Options {
	return Options{
		Target: t, Until: "merged",
		Interval: 30 * time.Second, CommentInterval: time.Minute,
		BlockLabels: []string{"do-not-merge"}, TagPrefix: "v",
		Bots:         []string{"github-actions[bot]", "dependabot[bot]", "graphite-app[bot]"},
		BlockSignals: []string{"graphite_failed"},
	}
}

func (o Options) Validate() error {
	if err := o.Target.Validate(); err != nil {
		return err
	}
	if o.Until != "merged" && o.Until != "event" && o.Until != "release" {
		return errors.New("--until must be event, merged or release")
	}
	if o.Follow && o.Until == "event" {
		return errors.New("--follow requires merged or release")
	}
	if o.Interval <= 0 || o.CommentInterval <= 0 {
		return errors.New("polling intervals must be positive")
	}
	if o.Workflow != "" && !workflowPattern.MatchString(o.Workflow) {
		return errors.New("--workflow expects a numeric workflow ID or a .yml/.yaml filename")
	}
	return nil
}

// Event is a single JSONL record. TS is the source time when available.
type Event struct {
	Target
	Type     string    `json:"type"`
	TS       time.Time `json:"ts"`
	URL      string    `json:"url"`
	ID       string    `json:"id,omitempty"`
	Author   string    `json:"author,omitempty"`
	State    string    `json:"state,omitempty"`
	Head     string    `json:"head_sha,omitempty"`
	MergeSHA string    `json:"merge_sha,omitempty"`
	Workflow string    `json:"workflow,omitempty"`
	Tag      string    `json:"tag,omitempty"`
	Attempt  int       `json:"attempt,omitempty"`
	Name     string    `json:"name,omitempty"`
	Body     string    `json:"body,omitempty"`
	Path     string    `json:"path,omitempty"`
	Line     int       `json:"line,omitempty"`
	Blocker  bool      `json:"blocker,omitempty"`
	Queue    *Queue    `json:"queue,omitempty"`
}

type Queue struct {
	Position int    `json:"position"`
	Depth    int    `json:"depth"`
	ETA      string `json:"eta,omitempty"`
	Paused   bool   `json:"paused"`
}

// Observation can be silent on the first poll, for example when the
// initial state is absence from a queue.
type Observation struct {
	Event
	Baseline bool
}

// Provider observes optional, read-only signals. Return a stable ID and
// meaningful state (excluding volatile estimates) for each current signal.
// Errors are advisory. Implementations must honor ctx.
type Provider interface {
	Observe(ctx context.Context, target Target, conversation []Event) ([]Observation, error)
}

// Cursor holds opaque replay markers, never tokens or comment bodies.
type Cursor map[string]string

// Update carries a delta to apply only after delivering Event. A nil Event
// marks a baseline or status update. Done marks the final event.
type Update struct {
	Event  *Event `json:"event,omitempty"`
	Set    Cursor `json:"set,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
	Status string `json:"status,omitempty"`
	Done   bool   `json:"done,omitempty"`
}

// Apply records an acknowledged update in a non-nil cursor. Keys starting
// with ! belong to the current watch only, including reconnects.
func (c Cursor) Apply(u Update) {
	if u.Clear {
		clear(c)
	}
	for k, v := range u.Set {
		c[k] = v
	}
}

var ErrBlocked = errors.New("watch blocked")
