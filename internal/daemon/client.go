package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/darron/prw"
)

func client(path string) *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, ResponseHeaderTimeout: 5 * time.Second,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				if err := private(filepath.Dir(path), os.ModeDir); err != nil {
					return nil, err
				}
				if err := private(path, os.ModeSocket); err != nil {
					return nil, err
				}
				d := net.Dialer{Timeout: time.Second}
				return d.DialContext(ctx, "unix", path)
			}},
	}
}

func List(ctx context.Context, path string) ([]Summary, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/v1/ps", nil)
	if err != nil {
		return nil, err
	}
	res, err := client(path).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("daemon ps: %s", res.Status)
	}
	var rows []Summary
	err = json.NewDecoder(res.Body).Decode(&rows)
	return rows, err
}

// Watch re-sends only acknowledged state after stream loss. A terminal
// event carries its own disposition in case the result frame is lost.
func Watch(ctx context.Context, path string, in Request, plugin prw.Provider, send func(prw.Update) error) error {
	ctx, cancel := context.WithDeadline(ctx, in.Deadline)
	defer cancel()
	if in.Resume == nil {
		in.Resume = prw.Cursor{}
	}
	local := func() error {
		return prw.NewClient(in.Token).Watch(ctx, in.Options, in.Resume, plugin, send)
	}
	if path == "" {
		return local()
	}
	c := client(path)
	var retryUntil time.Time
	for {
		lost, err := stream(ctx, c, in, send)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !lost {
			return err
		}
		if retryUntil.IsZero() {
			if errors.Is(err, errUnavailable) {
				return local()
			}
			retryUntil = time.Now().Add(5 * time.Second)
			if err = send(prw.Update{Status: "daemon disconnected, reconnecting"}); err != nil {
				return err
			}
		}
		if time.Now().After(retryUntil) {
			if err = send(prw.Update{Status: "resuming locally"}); err != nil {
				return err
			}
			return local()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

var errUnavailable = errors.New("daemon unavailable")

func stream(ctx context.Context, c *http.Client, in Request, send func(prw.Update) error) (bool, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/watch", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	res, err := c.Do(req)
	if err != nil {
		return true, errUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 {
		return false, fmt.Errorf("daemon watch: %s", res.Status)
	}
	dec := json.NewDecoder(res.Body)
	for {
		var f frame
		if err = dec.Decode(&f); err != nil {
			return true, err
		}
		switch f.Kind {
		case "status", "event":
			if f.Update.Event != nil && !f.Update.Done && acknowledged(in.Resume, f.Update.Set) {
				continue
			}
			if err = send(f.Update); err != nil {
				return false, err
			}
			in.Resume.Apply(f.Update)
			if f.Update.Done && f.Update.Event != nil {
				if f.Update.Event.Blocker {
					return false, prw.ErrBlocked
				}
				return false, nil
			}
		case "result":
			if f.Error == context.DeadlineExceeded.Error() {
				return false, context.DeadlineExceeded
			}
			if f.Error != "" {
				return false, errors.New(f.Error)
			}
			return false, nil
		default:
			return false, errors.New("unknown daemon frame")
		}
	}
}

func acknowledged(resume, delta prw.Cursor) bool {
	if len(delta) == 0 {
		return false
	}
	for key, v := range delta {
		if old, ok := resume[key]; !ok || old != v {
			return false
		}
	}
	return true
}
