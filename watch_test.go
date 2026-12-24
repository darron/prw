package prw

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var target = Target{Repo: "org/repo", PR: 42}

const (
	prPath       = "/repos/org/repo/pulls/42"
	conversation = "/repos/org/repo/issues/42/comments"
	reviews      = prPath + "/reviews"
	inline       = prPath + "/comments"
	openPR       = `{"state":"open","head":{"sha":"a"},"user":{"login":"owner"}}`
	mergedPR     = `{"state":"closed","merged":true,"merge_commit_sha":"abc"}`
	twoComments  = `[{"id":8,"body":"one","user":{"login":"sam"}},{"id":9,"body":"two","user":{"login":"sam"}}]`
)

func fixture(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c := NewClient("fixture")
	c.base = srv.URL
	return c
}

func api(t *testing.T, reply func(string, int) string) *Client {
	t.Helper()
	var round atomic.Int32
	return fixture(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == prPath {
			round.Add(1)
		}
		body := reply(path, int(round.Load()))
		if body == "" {
			switch {
			case path == prPath:
				body = openPR
			case path == reviews || path == inline || path == conversation:
				body = "[]"
			case strings.HasSuffix(path, "/check-runs"):
				body = `{"check_runs":[]}`
			default:
				t.Errorf("unexpected API request %s", r.URL)
				http.Error(w, "unexpected", 404)
				return
			}
		}
		if body == "denied" {
			http.Error(w, "private data", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, body)
	})
}

func fast() Options {
	o := Defaults(target)
	o.Interval = time.Millisecond
	o.CommentInterval = time.Millisecond
	return o
}

func collect(t *testing.T, c *Client, o Options, cur Cursor) ([]Event, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var events []Event
	err := c.Watch(ctx, o, cur, nil, func(u Update) error {
		if u.Event != nil {
			if u.Event.Target != target || u.Event.TS.IsZero() || u.Event.URL == "" {
				t.Errorf("incomplete event: %+v", u.Event)
			}
			events = append(events, *u.Event)
		}
		cur.Apply(u)
		return nil
	})
	return events, err
}

func types(events []Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.Type
	}
	return out
}

func TestStartupAndLiveBlockersPreserveBothComments(t *testing.T) {
	for kind, field := range map[string]string{"draft": `"draft":true`, "block_label": `"labels":[{"name":"DO-NOT-MERGE"}]`, "conflict": `"mergeable":false`} {
		for _, start := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/poll%d", kind, start), func(t *testing.T) {
				c := api(t, func(path string, n int) string {
					if path == prPath && n > start+1 {
						return mergedPR
					}
					if path == prPath && n >= start {
						return "{" + field + "," + openPR[1:]
					}
					if path == conversation && n > start {
						return twoComments
					}
					return ""
				})
				o := fast()
				o.Follow = true
				events, err := collect(t, c, o, Cursor{})
				if err != nil || !slices.Equal(types(events), []string{kind, "comment", "comment", "merged"}) || events[1].Body != "one" || events[2].Body != "two" || !events[0].Blocker || !events[1].Blocker {
					t.Fatalf("%+v %v", events, err)
				}
			})
		}
	}
}

func TestReplayAfterInterruptedDeliveryAndEarlyStop(t *testing.T) {
	c := api(t, func(path string, n int) string {
		if path == conversation && n >= 2 {
			return twoComments
		}
		if path == inline && n == 1 {
			return "denied"
		}
		return ""
	})
	cur := Cursor{}
	o := fast()
	_, err := collect(t, c, o, cur)
	if err == nil || !strings.Contains(err.Error(), "403") || cur["baseline:inline"] != "" || cur["baseline:comment"] == "" {
		t.Fatalf("partial baseline: %v %v", cur, err)
	}
	err = c.Watch(t.Context(), o, cur, nil, func(u Update) error {
		if u.Event != nil {
			return io.ErrClosedPipe
		}
		cur.Apply(u)
		return nil
	})
	if !errors.Is(err, io.ErrClosedPipe) || cur["comment:8"] != "" {
		t.Fatalf("lost event: %v %v", cur, err)
	}
	for _, want := range []string{"one", "two"} {
		events, err := collect(t, c, o, cur)
		if !errors.Is(err, ErrBlocked) || len(events) != 1 || events[0].Body != want {
			t.Fatalf("want %s: %+v %v", want, events, err)
		}
	}
}

func TestReviewStateAndBotEditOnSameID(t *testing.T) {
	c := api(t, func(path string, n int) string {
		switch path {
		case prPath:
			if n == 3 {
				return mergedPR
			}
		case reviews:
			state := "CHANGES_REQUESTED"
			if n > 1 {
				state = "DISMISSED"
			}
			return fmt.Sprintf(`[{"id":7,"user":{"login":"sam"},"state":"%s"}]`, state)
		case conversation:
			return fmt.Sprintf(`[{"id":7,"user":{"login":"ci"},"body":"build %d"},{"id":8,"user":{"login":"owner"},"body":"try %d"}]`, n, n)
		}
		return ""
	})
	o := fast()
	o.Follow = true
	o.Bots = []string{"ci"}
	events, err := collect(t, c, o, Cursor{})
	if err != nil || !slices.Equal(types(events), []string{"review", "review", "comment", "comment", "merged"}) || !events[0].Blocker || events[1].State != "DISMISSED" || events[2].Body != "build 2" {
		t.Fatalf("%+v %v", events, err)
	}
	for _, e := range events[1:] {
		if e.Blocker {
			t.Errorf("unexpected blocker %+v", e)
		}
	}
}

func TestChecksBoundToHeadAndClosureTerminal(t *testing.T) {
	c := api(t, func(path string, n int) string {
		if path == prPath && n > 3 {
			return `{"state":"closed"}`
		}
		if path == prPath && n > 1 {
			return strings.Replace(openPR, `"a"`, `"b"`, 1)
		}
		if strings.HasSuffix(path, "/check-runs") {
			return `{"check_runs":[{"id":1,"head_sha":"a","conclusion":"failure"},{"id":1,"head_sha":"b","conclusion":"failure"},{"id":2,"head_sha":"b","conclusion":"neutral"}]}`
		}
		return ""
	})
	o := fast()
	o.Follow = true
	cur := Cursor{}
	events, err := collect(t, c, o, cur)
	if !errors.Is(err, ErrBlocked) || !slices.Equal(types(events), []string{"check_failed", "head_changed", "check_failed", "closed"}) || events[0].ID == events[2].ID || events[1].Blocker || !events[3].Blocker || len(cur) != 0 {
		t.Fatalf("%+v %v %v", events, err, cur)
	}
}

func TestEventApprovalAndSupersededRequest(t *testing.T) {
	c := api(t, func(path string, n int) string {
		if path != reviews {
			return ""
		}
		if n == 1 {
			return `[{"id":1,"state":"CHANGES_REQUESTED"},{"id":2,"state":"APPROVED"}]`
		}
		return `[{"id":1,"state":"CHANGES_REQUESTED"},{"id":2,"state":"APPROVED"},{"id":3,"state":"APPROVED"}]`
	})
	o := fast()
	o.Until = "event"
	events, err := collect(t, c, o, Cursor{})
	if err != nil || len(events) != 1 || events[0].ID != "review:3" || events[0].Blocker {
		t.Fatalf("%+v %v", events, err)
	}
}

func TestReleaseExactTagWorkflowAndAttempt(t *testing.T) {
	for _, tc := range []struct {
		workflow, goal, conclusion string
		blocked                    bool
	}{
		{"", "tag_ready", "", false}, {"ship.yml", "release_succeeded", "success", false}, {"123", "release_failed", "failure", true},
	} {
		t.Run(tc.goal, func(t *testing.T) {
			c := api(t, func(path string, _ int) string {
				switch path {
				case prPath:
					return mergedPR
				case "/repos/org/repo/tags":
					// The list endpoint returns the peeled commit for annotated tags.
					return `[{"name":"v-wrong","commit":{"sha":"abc123"}},{"name":"other","commit":{"sha":"abc"}},{"name":"v1","commit":{"sha":"abc"},"node_id":"annotated"}]`
				case "/repos/org/repo/actions/workflows/" + tc.workflow + "/runs":
					return fmt.Sprintf(`{"workflow_runs":[
     {"id":99,"name":"Ship","path":".github/workflows/other.yml","workflow_id":124,"head_sha":"abc","head_branch":"v1","status":"completed","conclusion":"failure"},
     {"id":98,"path":".github/workflows/ship.yml","workflow_id":123,"head_sha":"abc","head_branch":"main","status":"completed","conclusion":"failure"},
     {"id":97,"path":".github/workflows/ship.yml","workflow_id":123,"head_sha":"def","head_branch":"v1","status":"completed","conclusion":"failure"},
     {"id":42,"path":".github/workflows/ship.yml","workflow_id":123,"head_sha":"abc","head_branch":"v1","run_attempt":1,"status":"completed","conclusion":"failure"},
     {"id":42,"path":".github/workflows/ship.yml","workflow_id":123,"head_sha":"abc","head_branch":"v1","run_attempt":2,"status":"completed","conclusion":"%s"}]}`, tc.conclusion)
				default:
					t.Errorf("unexpected request %s", path)
					return "denied"
				}
			})
			o := fast()
			o.Until = "release"
			o.Workflow = tc.workflow
			o.Follow = true
			events, err := collect(t, c, o, Cursor{})
			if !slices.Equal(types(events), []string{"merged", "tag_created", tc.goal}) || events[1].Tag != "v1" || tc.blocked != errors.Is(err, ErrBlocked) || tc.workflow != "" && events[2].Attempt != 2 {
				t.Fatalf("%+v %v", events, err)
			}
		})
	}
}

type queueSequence struct{ poll int }

func (q *queueSequence) Observe(context.Context, Target, []Event) ([]Observation, error) {
	q.poll++
	obs := Observation{Event: Event{ID: "queue", Type: "graphite_absent"}, Baseline: true}
	switch q.poll {
	case 2, 3:
		obs.Type = "graphite_queued"
		obs.Baseline = false
		obs.Queue = &Queue{Position: 1, Depth: 1, ETA: fmt.Sprintf("%dm", 5-q.poll)}
	case 4:
		return nil, errors.New("optional provider offline")
	case 6:
		obs.Type = "graphite_failed"
		obs.Baseline = false
	}
	return []Observation{obs}, nil
}

func TestSignalsAreAdvisoryExceptConfiguredBlockers(t *testing.T) {
	for _, block := range []bool{true, false} {
		c := api(t, func(path string, n int) string {
			if n > 6 && path == prPath {
				return mergedPR
			}
			return ""
		})
		o := fast()
		if !block {
			o.BlockSignals = nil
		}
		var got []Event
		var statuses int
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		err := c.Watch(ctx, o, nil, &queueSequence{}, func(u Update) error {
			if u.Status != "" {
				statuses++
			}
			if u.Event != nil {
				got = append(got, *u.Event)
			}
			return nil
		})
		cancel()
		want := []string{"graphite_queued", "graphite_absent", "graphite_failed"}
		if !block {
			want = append(want, "merged")
		}
		if !slices.Equal(types(got), want) || errors.Is(err, ErrBlocked) != block || statuses != 2 {
			t.Fatalf("events %v error %v statuses %d", got, err, statuses)
		}
	}
}
