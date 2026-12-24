package graphite

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darron/prw"
)

func TestConcurrentSnapshotCache(t *testing.T) {
	var n atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	p := New(func(ctx context.Context, repo string) (Snapshot, error) {
		if n.Add(1) == 1 {
			close(started)
		}
		select {
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		case <-release:
		}
		return Snapshot{TS: time.Now(), Items: []Item{{PR: 1}, {PR: 4, ETA: "5m"}}, Paused: true, Failed: []int{2}}, nil
	})
	var group sync.WaitGroup
	for range 10 {
		group.Go(func() {
			rows, err := p.Observe(t.Context(), prw.Target{Repo: "a/b", PR: 4}, nil)
			if err != nil || len(rows) != 1 || rows[0].Queue.Position != 2 || rows[0].Queue.Depth != 2 || rows[0].Queue.ETA != "5m" || !rows[0].Queue.Paused {
				t.Error(rows, err)
			}
		})
	}
	<-started
	close(release)
	group.Wait()
	for id, want := range map[int]string{2: "graphite_failed", 3: "graphite_absent", 1: "graphite_queued"} {
		rows, err := p.Observe(t.Context(), prw.Target{Repo: "a/b", PR: id}, nil)
		if err != nil || rows[0].Type != want || rows[0].Baseline != (id == 3) {
			t.Fatal(rows, err)
		}
	}
	if n.Load() != 1 {
		t.Fatal(n.Load())
	}
}

func TestErrorsAreNotCachedAndETAIsNotState(t *testing.T) {
	n := 0
	p := New(func(context.Context, string) (Snapshot, error) {
		n++
		if n == 1 {
			return Snapshot{}, errors.New("offline")
		}
		eta := "2m"
		if n == 3 {
			eta = "1m"
		}
		return Snapshot{Items: []Item{{PR: 1, ETA: eta}}}, nil
	})
	target := prw.Target{Repo: "a/b", PR: 1}
	if _, err := p.Observe(t.Context(), target, nil); err == nil {
		t.Fatal("missing error")
	}
	a, err := p.Observe(t.Context(), target, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.cache["a/b"].expires = time.Now().Add(-time.Second)
	b, err := p.Observe(t.Context(), target, nil)
	if err != nil || a[0].State != b[0].State || a[0].Queue.ETA == b[0].Queue.ETA {
		t.Fatal(a, b, err)
	}
}

func TestGraphiteCommentIdentityAndEdits(t *testing.T) {
	p := New(nil)
	comments := []prw.Event{{Author: "someone", Body: "failed in merge queue"}}
	rows, err := p.Observe(t.Context(), prw.Target{}, comments)
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	comments[0].Author = "graphite-app[bot]"
	for body, want := range map[string]string{"Added to the merge queue": "graphite_queued", "Removed from the merge queue": "graphite_failed", "Merged through the merge queue": "graphite_merged"} {
		comments[0].Body = body
		rows, err = p.Observe(t.Context(), prw.Target{}, comments)
		if err != nil || len(rows) != 1 || rows[0].Type != want {
			t.Fatal(rows, err)
		}
	}
}
