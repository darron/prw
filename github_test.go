package prw

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConditionalPaginationRetainsNextAcross304(t *testing.T) {
	var calls atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("wrong credentials")
		}
		n := r.URL.Query().Get("page")
		if n == "" {
			n = "1"
		}
		if r.Header.Get("If-None-Match") == n {
			w.WriteHeader(304)
			return
		}
		if n != "3" {
			next := "2"
			if n == "2" {
				next = "3"
			}
			w.Header().Set("Link", `</items?page=`+next+`>; rel="next"`)
		}
		w.Header().Set("ETag", n)
		number, err := strconv.Atoi(n)
		if err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, "["+strconv.Itoa(number)+"]")
	})
	for range 2 {
		got, err := list[int](t.Context(), c, "/items", "")
		if err != nil || !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatalf("pages %v %v", got, err)
		}
	}
	if calls.Load() != 6 {
		t.Fatal(calls.Load())
	}
}

func TestRejectCrossOriginPaginationAndRedirect(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://example.org", http.StatusFound)
			return
		}
		w.Header().Set("Link", `<https://example.org/next>; rel="next"`)
		_, _ = io.WriteString(w, "[]")
	})
	for _, path := range []string{"/redirect", "/items"} {
		if _, err := list[int](t.Context(), c, path, ""); err == nil {
			t.Fatal("accepted", path)
		}
	}
}

func TestRateLimitAndCancellation(t *testing.T) {
	var calls atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
		case 2:
			_, _ = io.WriteString(w, "[]")
		default:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(403)
		}
	})
	if _, err := list[int](t.Context(), c, "/items", ""); err != nil || calls.Load() != 2 {
		t.Fatal(calls.Load(), err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := list[int](ctx, c, "/items", ""); !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 3 {
		t.Fatal(calls.Load(), err)
	}
}

func TestCommentsMergeAndFilter(t *testing.T) {
	c := api(t, func(path string, _ int) string {
		switch path {
		case inline:
			return `[{"id":1,"path":"foo.go","original_line":12,"html_url":"https://example.org/inline","user":{"login":"Sam"},"created_at":"2026-09-03T00:00:00Z"}]`
		case conversation:
			return `[{"id":2,"user":{"login":"pat"},"created_at":"2026-09-01T00:00:00Z"}]`
		case reviews:
			return `[{"id":3,"state":"COMMENTED","body":" "},{"id":4,"state":"APPROVED","user":{"login":"Lee"},"submitted_at":"2026-09-02T00:00:00Z"}]`
		}
		return ""
	})
	rows, err := c.Comments(t.Context(), target, Filter{})
	if err != nil || !slices.Equal(types(rows), []string{"comment", "review", "inline"}) || rows[2].Path != "foo.go" || rows[2].Line != 12 || !strings.HasSuffix(rows[2].URL, "inline") {
		t.Fatal(rows, err)
	}
	rows, err = c.Comments(t.Context(), target, Filter{Since: rows[1].TS, Authors: []string{"sam", "lee", "pat"}, Exclude: []string{"lee"}})
	if err != nil || len(rows) != 1 || rows[0].Author != "Sam" {
		t.Fatal(rows, err)
	}
}
