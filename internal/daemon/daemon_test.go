package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darron/prw"
)

func socket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "prw-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "watch.sock")
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSharedServerAndCancellation(t *testing.T) {
	path := socket(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	requests := make(chan string, 4)
	var calls atomic.Int32
	old := http.DefaultTransport
	http.DefaultTransport = transport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		requests <- r.Header.Get("Authorization")
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	defer func() { http.DefaultTransport = old }()
	srv := &Server{}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ctx, path) }()
	for {
		if _, err := List(ctx, path); err == nil {
			break
		}
		select {
		case err := <-stopped:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if err = (&Server{}).Serve(ctx, path); err == nil {
		t.Fatal("second daemon took socket")
	}
	child, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 3)
	for _, credential := range []string{"first", "first", "second"} {
		in := Request{Deadline: time.Now().Add(time.Minute), Options: prw.Defaults(prw.Target{Repo: "org/repo", PR: 1}), Token: credential}
		go func() { done <- Watch(child, path, in, nil, func(prw.Update) error { return nil }) }()
		select {
		case got := <-requests:
			if got != "Bearer "+credential {
				t.Fatalf("credentials mixed up: %q", got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	rows, err := List(ctx, path)
	if err != nil || len(rows) != 3 || calls.Load() != 3 {
		t.Fatalf("ps %v %v calls %d", rows, err, calls.Load())
	}
	srv.mu.Lock()
	n := len(srv.clients)
	srv.mu.Unlock()
	if n != 2 {
		t.Fatal("clients", n)
	}
	stop()
	for range 3 {
		if err = <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	for {
		rows, err = List(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
	}
	cancel()
	if err = <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestStreamLossResumesAcknowledgedEventsWithOriginalDeadline(t *testing.T) {
	path := socket(t)
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var count atomic.Int32
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in Request
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		if !in.Deadline.Equal(deadline) {
			t.Error("extended deadline")
		}
		if count.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"Kind":"event","Update":{"event":{"type":"comment","id":"a"},"set":{"a":"read"}}}`+"\n"+`{"Kind":"eve`)
			return
		}
		if in.Resume["a"] != "read" {
			t.Error("missing resume marker")
		}
		_, _ = io.WriteString(w, `{"Kind":"event","Update":{"event":{"type":"comment","id":"a"},"set":{"a":"read"}}`+"}\n")
		_, _ = io.WriteString(w, `{"Kind":"event","Update":{"event":{"type":"merged"},"done":true,"clear":true}}`+"\n")
	})}
	go func() { _ = srv.Serve(l) }()
	defer func() { _ = srv.Close() }()
	var ids []string
	err = Watch(t.Context(), path, Request{Deadline: deadline}, nil, func(u prw.Update) error {
		if u.Event != nil {
			ids = append(ids, u.Event.Type)
		}
		return nil
	})
	if err != nil || len(ids) != 2 || ids[0] != "comment" || ids[1] != "merged" || count.Load() != 2 {
		t.Fatal(ids, err, count.Load())
	}
}

func TestRefuseNonSocket(t *testing.T) {
	path := socket(t)
	if err := os.WriteFile(path, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&Server{}).Serve(t.Context(), path); err == nil {
		t.Fatal("accepted regular file")
	}
	b, err := os.ReadFile(path) // #nosec G304 -- fixture created in private test directory.
	if err != nil || string(b) != "keep me" {
		t.Fatal(err, string(b))
	}
}
