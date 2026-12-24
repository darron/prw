package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/darron/prw"
)

// Health is intentionally independent of credentials and upstream API access.
type Health struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
	Manager string `json:"manager"`
	Watches int    `json:"watches"`
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	count := len(s.watches)
	s.mu.Unlock()
	manager := s.Manager
	if manager == "" {
		manager = "foreground"
	}
	_ = json.NewEncoder(w).Encode(Health{PID: os.Getpid(), Version: prw.Version, Manager: manager, Watches: count})
}

func Probe(ctx context.Context, path string) (Health, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/v1/health", nil)
	if err != nil {
		return Health{}, err
	}
	res, err := client(path).Do(req)
	if err != nil {
		return Health{}, err
	}
	defer func() { _ = res.Body.Close() }()
	var h Health
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&h) != nil || h.PID <= 0 || h.Version == "" || h.Manager == "" {
		return Health{}, errors.New("invalid daemon health response")
	}
	return h, nil
}
