// Package daemon streams watches over a private, versioned Unix socket.
// Only the attached reader writes cursors, after successful stdout delivery.
package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/darron/prw"
)

type Request struct {
	Options  prw.Options
	Deadline time.Time
	Token    string
	Resume   prw.Cursor
	Graphite bool
}

type Summary struct {
	ID int `json:"id"`
	prw.Target
	Until    string    `json:"until"`
	Deadline time.Time `json:"deadline"`
	Status   string    `json:"status"`
}

type frame struct {
	Kind   string
	Update prw.Update
	Error  string
}

type Server struct {
	Manager  string
	Ready    func()
	Graphite prw.Provider
	mu       sync.Mutex
	watches  map[int]Summary
	clients  map[[32]byte]*prw.Client
	next     int
}

func private(path string, kind os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() || info.Mode().Type() != kind || info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("expected a private user-owned path at %s", path)
	}
	return nil
}

func (s *Server) Serve(ctx context.Context, path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if err := private(dir, os.ModeDir); err != nil {
		return err
	}
	// Serialize startup and stale socket removal across daemon instances.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- private, owner-checked directory.
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("daemon already running")
	}
	if err = private(path, os.ModeSocket); err == nil {
		if err = os.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: time.Minute}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	if s.Ready != nil {
		s.Ready()
	}
	err = srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/watch", s.watch)
	mux.HandleFunc("GET /v1/ps", s.ps)
	mux.HandleFunc("GET /v1/health", s.health)
	return mux
}

func (s *Server) ps(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	rows := make([]Summary, 0, len(s.watches))
	for _, v := range s.watches {
		rows = append(rows, v)
	}
	s.mu.Unlock()
	slices.SortFunc(rows, func(a, b Summary) int { return a.ID - b.ID })
	_ = json.NewEncoder(w).Encode(rows)
}

func (s *Server) register(in Request) (*prw.Client, Summary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watches == nil {
		s.watches = make(map[int]Summary)
	}
	if s.clients == nil {
		s.clients = make(map[[32]byte]*prw.Client)
	}
	key := sha256.Sum256([]byte(in.Token))
	c := s.clients[key]
	if c == nil {
		c = prw.NewClient(in.Token)
		if len(s.clients) >= 8 {
			for k := range s.clients {
				delete(s.clients, k)
				break
			}
		}
		s.clients[key] = c
	}
	s.next++
	v := Summary{ID: s.next, Target: in.Options.Target, Until: in.Options.Until, Deadline: in.Deadline, Status: "watching"}
	s.watches[v.ID] = v
	return c, v
}

func (s *Server) watch(w http.ResponseWriter, r *http.Request) {
	var in Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&in); err != nil || in.Options.Validate() != nil || in.Deadline.IsZero() {
		http.Error(w, "bad watch request", 400)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), in.Deadline)
	defer cancel()
	c, v := s.register(in)
	defer func() { s.mu.Lock(); delete(s.watches, v.ID); s.mu.Unlock() }()
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	controller := http.NewResponseController(w)
	send := func(f frame) error {
		if err := controller.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
			return err
		}
		if err := enc.Encode(f); err != nil {
			return err
		}
		if err := controller.Flush(); err != nil {
			return err
		}
		return controller.SetWriteDeadline(time.Time{})
	}
	if err := send(frame{Kind: "status", Update: prw.Update{Status: "attached to daemon"}}); err != nil {
		return
	}
	var plugin prw.Provider
	if in.Graphite {
		plugin = s.Graphite
	}
	err := c.Watch(ctx, in.Options, in.Resume, plugin, func(u prw.Update) error {
		kind := "status"
		if u.Event != nil {
			kind = "event"
			v.Status = u.Event.Type
			s.mu.Lock()
			s.watches[v.ID] = v
			s.mu.Unlock()
		}
		return send(frame{Kind: kind, Update: u})
	})
	result := frame{Kind: "result"}
	if err != nil {
		result.Error = err.Error()
	}
	_ = send(result)
}
