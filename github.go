package prw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxPage = 16 << 20
const maxCache = 32 << 20

type page struct {
	body       []byte
	next, etag string
}

// Client owns a bounded conditional request cache for one credential and origin.
type Client struct {
	base, token string
	http        *http.Client
	mu          sync.Mutex
	pages       map[string]page
	size        int
}

func NewClient(token string) *Client {
	return &Client{base: "https://api.github.com", token: token, pages: make(map[string]page),
		http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func (c *Client) store(key string, p page) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.size -= len(c.pages[key].body)
	delete(c.pages, key)
	if p.etag == "" {
		return
	}
	for k, v := range c.pages {
		if c.size+len(p.body) <= maxCache && len(c.pages) < 256 {
			break
		}
		delete(c.pages, k)
		c.size -= len(v.body)
	}
	c.pages[key] = p
	c.size += len(p.body)
}

func (c *Client) fetch(ctx context.Context, address string) (page, error) {
	if !strings.HasPrefix(address, c.base+"/") {
		return page{}, errors.New("refused off-origin GitHub pagination link")
	}
	c.mu.Lock()
	cached := c.pages[address]
	c.mu.Unlock()
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return page{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "prw/"+Version)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
		res, err := c.http.Do(req)
		delay := time.Second << min(attempt, 5)
		if err == nil {
			if res.StatusCode == http.StatusNotModified && cached.etag != "" {
				_ = res.Body.Close()
				return cached, nil
			}
			if res.StatusCode == http.StatusOK {
				body, readErr := io.ReadAll(io.LimitReader(res.Body, maxPage+1))
				_ = res.Body.Close()
				if readErr != nil {
					return page{}, readErr
				}
				if len(body) > maxPage {
					return page{}, errors.New("GitHub page exceeds 16 MiB")
				}
				p := page{body: body, etag: res.Header.Get("ETag")}
				if m := nextLink.FindStringSubmatch(res.Header.Get("Link")); m != nil {
					next, e := req.URL.Parse(m[1])
					if e != nil {
						return page{}, e
					}
					p.next = next.String()
				}
				c.store(address, p)
				return p, nil
			}
			detail, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
			_ = res.Body.Close()
			err = fmt.Errorf("GitHub %s returned HTTP %d", req.URL.Path, res.StatusCode)
			limited := res.StatusCode == 429 || (res.StatusCode == 403 && (res.Header.Get("X-RateLimit-Remaining") == "0" || res.Header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(string(detail)), "secondary rate limit")))
			if limited {
				delay = retryDelay(res.Header, attempt)
			} else if res.StatusCode < 500 && res.StatusCode != 408 {
				return page{}, err
			}
			if !limited && attempt >= 4 {
				return page{}, err
			}
		} else if attempt >= 4 {
			return page{}, err
		}
		if err = wait(ctx, delay); err != nil {
			return page{}, err
		}
	}
}

func retryDelay(h http.Header, attempt int) time.Duration {
	if n, err := strconv.Atoi(h.Get("Retry-After")); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(h.Get("Retry-After")); err == nil {
		return max(time.Second, time.Until(t))
	}
	if n, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && h.Get("X-RateLimit-Remaining") == "0" {
		return max(time.Second, time.Until(time.Unix(n+1, 0)))
	}
	return time.Minute << min(attempt, 4)
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (c *Client) get(ctx context.Context, path string, dst any) error {
	p, err := c.fetch(ctx, c.base+path)
	if err != nil {
		return err
	}
	return json.Unmarshal(p.body, dst)
}

// list handles both array endpoints and named result arrays.
func list[T any](ctx context.Context, c *Client, path, field string) ([]T, error) {
	u, err := url.Parse(c.base + path)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("per_page", "100")
	u.RawQuery = q.Encode()
	seen := make(map[string]bool)
	out := []T{}
	for address := u.String(); address != ""; {
		if seen[address] || len(seen) >= 1000 {
			return nil, errors.New("GitHub pagination loop or excessive page count")
		}
		seen[address] = true
		p, err := c.fetch(ctx, address)
		if err != nil {
			return nil, err
		}
		body := p.body
		if field != "" {
			var envelope map[string]json.RawMessage
			if err = json.Unmarshal(body, &envelope); err != nil {
				return nil, err
			}
			body = envelope[field]
		}
		var items []T
		if err = json.Unmarshal(body, &items); err != nil {
			return nil, err
		}
		out = append(out, items...)
		address = p.next
	}
	return out, nil
}
