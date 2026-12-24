package prw

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

type pull struct {
	State         string
	Merged, Draft bool
	Mergeable     *bool
	MergeState    string `json:"mergeable_state"`
	MergeSHA      string `json:"merge_commit_sha"`
	User          user
	Head          struct{ SHA string }
	Labels        []struct{ Name string }
}

type check struct {
	ID               int64
	Name, Conclusion string
	SHA              string `json:"head_sha"`
	URL              string `json:"html_url"`
}

type watcher struct {
	*Client
	Options
	ctx          context.Context
	seen         Cursor
	send         func(Update) error
	provider     Provider
	conversation []Event
}

var errReached = errors.New("goal reached")

// Watch streams updates synchronously. The caller owns resume and should
// apply successful updates to it for replay. Watch takes a copy at entry.
// ErrBlocked identifies actionable stops and terminal failures.
func (c *Client) Watch(ctx context.Context, o Options, resume Cursor, p Provider, send func(Update) error) error {
	if err := o.Validate(); err != nil {
		return err
	}
	if send == nil {
		return errors.New("missing watch callback")
	}
	w := watcher{Client: c, Options: o, ctx: ctx, seen: Cursor{}, send: send, provider: p}
	maps.Copy(w.seen, resume)
	err := w.loop()
	if errors.Is(err, errReached) {
		return nil
	}
	return err
}

func (w *watcher) update(u Update) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if err := w.send(u); err != nil {
		return err
	}
	w.seen.Apply(u)
	if u.Done {
		if u.Event.Blocker {
			return ErrBlocked
		}
		return errReached
	}
	return nil
}

func (w *watcher) emit(e Event, delta Cursor, terminal bool) error {
	e.Target = w.Target
	if e.TS.IsZero() {
		e.TS = time.Now().UTC()
	}
	if e.URL == "" {
		e.URL = w.URL()
	}
	done := terminal || (e.Blocker && !w.Follow) || w.Until == "event"
	return w.update(Update{Event: &e, Set: delta, Clear: e.Type == "merged" || e.Type == "closed", Done: done})
}

func (w *watcher) loop() error {
	var nextState, nextComments time.Time
	var pr pull
	for {
		now := time.Now()
		if w.seen["!merge"] != "" {
			if err := w.release(w.seen["!merge"]); err != nil {
				return err
			}
			if err := wait(w.ctx, w.Interval); err != nil {
				return err
			}
			continue
		}
		stateDue, commentsDue := !now.Before(nextState), !now.Before(nextComments)
		if stateDue {
			pr = pull{}
			if err := w.get(w.ctx, w.path(), &pr); err != nil {
				return err
			}
			if pr.Merged {
				if pr.MergeSHA == "" && w.Until == "release" {
					return errors.New("merged PR has no merge commit SHA")
				}
				if err := w.emit(Event{Type: "merged", MergeSHA: pr.MergeSHA, Head: pr.Head.SHA}, w.releaseResume(pr.MergeSHA), w.Until != "release"); err != nil {
					return err
				}
				continue
			}
			if pr.State == "closed" {
				return w.emit(Event{Type: "closed", Blocker: true}, nil, true)
			}
			if pr.State != "open" || pr.Head.SHA == "" {
				return errors.New("invalid GitHub pull request response")
			}
			nextState = now.Add(w.Interval)
		}
		if commentsDue {
			nextComments = now.Add(w.CommentInterval)
		}
		if err := w.poll(pr, stateDue, commentsDue); err != nil {
			return err
		}
		if err := wait(w.ctx, time.Until(earlier(nextState, nextComments))); err != nil {
			return err
		}
	}
}

func (w *watcher) releaseResume(sha string) Cursor {
	if w.Until == "release" {
		return Cursor{"!merge": sha}
	}
	return nil
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type change struct {
	event      Event
	key, value string
}

func (w *watcher) poll(pr pull, state, comments bool) error {
	var pending []change
	// Establish every available baseline before any early policy exit.
	for _, kind := range []string{"review", "comment", "inline"} {
		if (kind == "review" && !state) || (kind != "review" && !comments) {
			continue
		}
		rows, err := w.feed(w.ctx, w.Target, kind)
		if err != nil {
			return err
		}
		if kind == "comment" && w.provider != nil {
			w.conversation = make([]Event, 0, len(rows))
			for _, r := range rows {
				w.conversation = append(w.conversation, r.Event)
			}
		}
		changes, err := w.diff(kind, pr.User.Login, rows)
		if err != nil {
			return err
		}
		pending = append(pending, changes...)
	}
	if state {
		if err := w.policy(pr); err != nil {
			return err
		}
	}
	slices.SortStableFunc(pending, func(a, b change) int { return a.event.TS.Compare(b.event.TS) })
	for _, v := range pending {
		if err := w.emit(v.event, Cursor{v.key: v.value}, false); err != nil {
			return err
		}
	}
	if w.provider != nil {
		if err := w.signals(); err != nil {
			return err
		}
	}
	if state && !w.NoChecks {
		return w.checks(pr.Head.SHA)
	}
	return nil
}

func (w *watcher) diff(kind, author string, rows []entry) ([]change, error) {
	latest := map[string]string{}
	for _, r := range rows {
		if r.State == "CHANGES_REQUESTED" || r.State == "APPROVED" || r.State == "DISMISSED" {
			latest[strings.ToLower(r.Author)] = r.ID
		}
	}
	marker := "baseline:" + kind
	baseline := w.seen[marker] == ""
	initial := Cursor{marker: "1"}
	var changes []change
	for _, r := range rows {
		e := r.Event
		version := fmt.Sprintf("%s:%s:%x", r.State, r.updated.Format(time.RFC3339Nano), sha256.Sum256([]byte(r.Body)))
		if w.seen[r.ID] == version {
			continue
		}
		active := e.State == "CHANGES_REQUESTED" && latest[strings.ToLower(e.Author)] == e.ID
		if baseline && !active {
			initial[e.ID] = version
			continue
		}
		if !r.updated.IsZero() && w.seen[e.ID] != "" {
			e.TS = r.updated
		}
		human := !strings.EqualFold(e.Author, author) && !contains(w.Bots, e.Author)
		e.Blocker = active || (human && (kind != "review" || e.State == "COMMENTED"))
		changes = append(changes, change{e, e.ID, version})
	}
	if baseline {
		if err := w.update(Update{Set: initial}); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

func (w *watcher) policy(pr pull) error {
	head := pr.Head.SHA
	if old := w.seen["head"]; old != head {
		u := Update{Set: Cursor{"head": head}}
		if old != "" {
			if err := w.emit(Event{Type: "head_changed", Head: head}, u.Set, false); err != nil {
				return err
			}
		} else if err := w.update(u); err != nil {
			return err
		}
	}
	blocked := []string{}
	if w.Until != "event" {
		for _, label := range pr.Labels {
			if contains(w.BlockLabels, label.Name) {
				blocked = append(blocked, label.Name)
			}
		}
	}
	slices.Sort(blocked)
	for _, condition := range []struct{ kind, value string }{
		{"draft", present(pr.Draft && !w.AllowDraft && w.Until != "event")},
		{"block_label", strings.Join(blocked, ",")},
		{"conflict", present((pr.Mergeable != nil && !*pr.Mergeable) || pr.MergeState == "dirty")},
	} {
		key := "!" + condition.kind
		if w.seen[key] == condition.value {
			continue
		}
		delta := Cursor{key: condition.value}
		if condition.value == "" {
			if err := w.update(Update{Set: delta}); err != nil {
				return err
			}
			continue
		}
		e := Event{Type: condition.kind, Head: head, Blocker: true}
		if condition.kind == "block_label" {
			e.Name = condition.value
		}
		if err := w.emit(e, delta, false); err != nil {
			return err
		}
	}
	return nil
}

func present(b bool) string {
	if b {
		return "yes"
	}
	return ""
}

func (w *watcher) checks(head string) error {
	path := fmt.Sprintf("/repos/%s/commits/%s/check-runs?filter=latest", w.Repo, head)
	rows, err := list[check](w.ctx, w.Client, path, "check_runs")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.SHA != head {
			continue
		}
		switch r.Conclusion {
		case "failure", "timed_out", "action_required", "cancelled", "startup_failure", "stale":
		default:
			continue
		}
		id := fmt.Sprintf("check:%s:%d", head, r.ID)
		if w.seen[id] == r.Conclusion {
			continue
		}
		e := Event{Type: "check_failed", ID: id, Name: r.Name, State: r.Conclusion, Head: head, URL: r.URL, Blocker: true}
		if err = w.emit(e, Cursor{id: r.Conclusion}, false); err != nil {
			return err
		}
	}
	return nil
}

func (w *watcher) signals() error {
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	defer cancel()
	rows, err := w.provider.Observe(ctx, w.Target, w.conversation)
	if err != nil {
		if w.seen["!provider"] == "down" {
			return nil
		}
		return w.update(Update{Status: "optional provider unavailable, continuing GitHub watch", Set: Cursor{"!provider": "down"}})
	}
	if w.seen["!provider"] == "down" {
		if err = w.update(Update{Status: "optional provider recovered", Set: Cursor{"!provider": "up"}}); err != nil {
			return err
		}
	}
	for _, signal := range rows {
		e := signal.Event
		if e.ID == "" || e.Type == "" {
			continue
		}
		key := "signal:" + e.ID
		value := e.Type + ":" + e.State
		if signal.Baseline && w.seen[key] == "" {
			if err = w.update(Update{Set: Cursor{key: value}}); err != nil {
				return err
			}
			continue
		}
		if w.seen[key] == value {
			continue
		}
		e.Blocker = contains(w.BlockSignals, e.Type)
		if err = w.emit(e, Cursor{key: value}, false); err != nil {
			return err
		}
	}
	return nil
}
