// Package graphite derives queue signals from Graphite's GitHub comments
// or an explicitly supplied repository snapshot source. It never accesses
// browser credentials.
package graphite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darron/prw"
)

// Snapshot lists PRs in queue order. Failures are explicit, never inferred
// from a missing item. A missing snapshot is not an empty queue.
type Snapshot struct {
	TS     time.Time `json:"ts"`
	Paused bool      `json:"paused"`
	Items  []Item    `json:"items"`
	Failed []int     `json:"failed"`
}

type Item struct {
	PR  int    `json:"pr"`
	ETA string `json:"eta"`
}

type Source func(context.Context, string) (Snapshot, error)

type fetch struct {
	done    chan struct{}
	data    Snapshot
	err     error
	expires time.Time
}

// Plugin is safe to share across watches using the same authorization.
type Plugin struct {
	source Source
	mu     sync.Mutex
	cache  map[string]*fetch
}

func New(source Source) *Plugin { return &Plugin{source: source, cache: make(map[string]*fetch)} }

// Directory reads <root>/<owner>/<repo>.json written by a trusted exporter.
func Directory(root string) Source {
	return func(ctx context.Context, repo string) (Snapshot, error) {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		dir, err := os.OpenRoot(root)
		if err != nil {
			return Snapshot{}, err
		}
		defer func() { _ = dir.Close() }()
		f, err := dir.Open(repo + ".json")
		if err != nil {
			return Snapshot{}, err
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(io.LimitReader(f, 1<<20))
		if err != nil {
			return Snapshot{}, err
		}
		var s Snapshot
		if err = json.Unmarshal(b, &s); err != nil {
			return Snapshot{}, err
		}
		if s.Items == nil || s.TS.IsZero() || time.Since(s.TS) > 5*time.Minute || time.Until(s.TS) > time.Minute {
			return Snapshot{}, errors.New("missing or stale Graphite snapshot")
		}
		return s, nil
	}
}

func (p *Plugin) snapshot(ctx context.Context, repo string) (Snapshot, error) {
	p.mu.Lock()
	if f := p.cache[repo]; f != nil && (f.expires.IsZero() || time.Now().Before(f.expires)) {
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		case <-f.done:
			return f.data, f.err
		}
	}
	for k, v := range p.cache {
		if !v.expires.IsZero() && time.Now().After(v.expires) {
			delete(p.cache, k)
		}
	}
	f := &fetch{done: make(chan struct{})}
	p.cache[repo] = f
	p.mu.Unlock()
	f.data, f.err = p.source(ctx, repo)
	p.mu.Lock()
	if f.err != nil {
		delete(p.cache, repo)
	} else {
		f.expires = time.Now().Add(45 * time.Second)
	}
	close(f.done)
	p.mu.Unlock()
	return f.data, f.err
}

func (p *Plugin) Observe(ctx context.Context, t prw.Target, comments []prw.Event) ([]prw.Observation, error) {
	e := prw.Event{Target: t, ID: "graphite", URL: t.URL()}
	if p.source == nil {
		return fromComments(e, comments), nil
	}
	s, err := p.snapshot(ctx, t.Repo)
	if err != nil {
		return nil, err
	}
	e.TS = s.TS
	e.Queue = &prw.Queue{Depth: len(s.Items), Paused: s.Paused}
	e.Type = "graphite_absent"
	for i, item := range s.Items {
		if item.PR == t.PR {
			e.Queue.Position = i + 1
			e.Queue.ETA = item.ETA
			e.Type = "graphite_queued"
			e.State = fmt.Sprintf("%d/%d paused=%t", i+1, len(s.Items), s.Paused)
			break
		}
	}
	if slices.Contains(s.Failed, t.PR) {
		e.Type = "graphite_failed"
		e.State = "failed"
	}
	return []prw.Observation{{Event: e, Baseline: e.Type == "graphite_absent"}}, nil
}

func fromComments(e prw.Event, comments []prw.Event) []prw.Observation {
	for _, c := range comments {
		if !strings.EqualFold(c.Author, "graphite-app[bot]") {
			continue
		}
		body := strings.ToLower(c.Body)
		if !strings.Contains(body, "merge queue") {
			continue
		}
		switch {
		case strings.Contains(body, "failed"), strings.Contains(body, "removed from"), strings.Contains(body, "evicted"):
			e.Type = "graphite_failed"
		case strings.Contains(body, "merged"):
			e.Type = "graphite_merged"
		case strings.Contains(body, "added to"), strings.Contains(body, "enqueued"), strings.Contains(body, "queued"):
			e.Type = "graphite_queued"
		default:
			continue
		}
		e.URL = c.URL
		e.TS = c.TS
		e.State = c.ID
	}
	if e.Type == "" {
		return nil
	}
	return []prw.Observation{{Event: e}}
}
