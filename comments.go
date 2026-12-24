package prw

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

type user struct{ Login string }
type comment struct {
	ID                int64
	Body, State, Path string
	User              user
	URL               string `json:"html_url"`
	Line              int
	Original          int       `json:"original_line"`
	Created           time.Time `json:"created_at"`
	Submitted         time.Time `json:"submitted_at"`
	Updated           time.Time `json:"updated_at"`
}
type entry struct {
	Event
	updated time.Time
}

func (c *Client) feed(ctx context.Context, t Target, kind string) ([]entry, error) {
	path := t.path() + "/comments"
	switch kind {
	case "comment":
		path = fmt.Sprintf("/repos/%s/issues/%d/comments", t.Repo, t.PR)
	case "review":
		path = t.path() + "/reviews"
	}
	rows, err := list[comment](ctx, c, path, "")
	if err != nil {
		return nil, err
	}
	out := make([]entry, 0, len(rows))
	for _, r := range rows {
		if r.State == "PENDING" || (kind == "review" && r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "") {
			continue
		}
		if !r.Submitted.IsZero() {
			r.Created = r.Submitted
		}
		if r.Line == 0 {
			r.Line = r.Original
		}
		e := Event{Target: t, Type: kind, TS: r.Created, URL: r.URL, ID: fmt.Sprintf("%s:%d", kind, r.ID), Author: r.User.Login, State: r.State, Body: r.Body, Path: r.Path, Line: r.Line}
		out = append(out, entry{e, r.Updated})
	}
	return out, nil
}

type Filter struct {
	Since            time.Time
	Authors, Exclude []string
}

func contains(names []string, s string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, s) })
}

// Comments returns conversation, inline comments and substantive reviews
// in ascending creation order. Since is inclusive.
func (c *Client) Comments(ctx context.Context, t Target, f Filter) ([]Event, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	out := []Event{}
	for _, kind := range []string{"review", "comment", "inline"} {
		rows, err := c.feed(ctx, t, kind)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.TS.Before(f.Since) || len(f.Authors) > 0 && !contains(f.Authors, r.Author) || contains(f.Exclude, r.Author) {
				continue
			}
			out = append(out, r.Event)
		}
	}
	slices.SortStableFunc(out, func(a, b Event) int { return a.TS.Compare(b.TS) })
	return out, nil
}
