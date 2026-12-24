package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darron/prw"
)

func TestResolveAndConfigShowAgree(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "prw", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`repo: Org/Repo
pr: 15
interval: 1m
no_checks: true
graphite: true
block_labels: [hold]
repos:
  org/repo:
    timeout: 2h
    interval: 1s
    block_labels: []
  foo/bar:
    interval: 3s
    graphite: false
`), 0600); err != nil {
		t.Fatal(err)
	}
	resolve := func(args ...string) settings {
		var s settings
		if err := s.resolve(t.Context(), "watch", args, path, io.Discard); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := resolve()
	if !s.NoChecks || !s.graphite || s.PR != 15 || s.Repo != "Org/Repo" || len(s.BlockLabels) != 0 || s.Interval != time.Second || s.timeout != 2*time.Hour {
		t.Fatalf("%+v", s)
	}
	s = resolve("--url", "https://github.com/foo/bar/pull/1#discussion")
	if s.PR != 1 || s.Repo != "foo/bar" || s.graphite || s.Interval != 3*time.Second || !slices.Equal(s.BlockLabels, []string{"hold"}) {
		t.Fatalf("%+v", s)
	}
	t.Setenv("PRW_INTERVAL", "3m")
	t.Setenv("PRW_GRAPHITE", "false")
	t.Setenv("PRW_BLOCK_LABELS", "red,blue")
	t.Setenv("GH_TOKEN", "secret-test")
	s = resolve("--no-checks=false")
	if s.NoChecks || s.graphite || s.Interval != 3*time.Minute || len(s.BlockLabels) != 2 {
		t.Fatalf("%+v", s)
	}
	args := []string{"--interval", "4s", "--no-checks=false", "--block-labels=", "--graphite=false"}
	s = resolve(args...)
	var out bytes.Buffer
	err := run(t.Context(), append([]string{"config", "show"}, args...), &out, io.Discard)
	var v map[string]any
	if err != nil || json.Unmarshal(out.Bytes(), &v) != nil || v["interval"] != s.Interval.String() || v["no_checks"] != false || v["graphite"] != false || strings.Contains(out.String(), "secret-test") || !strings.Contains(out.String(), `"block_labels": []`) {
		t.Fatal(out.String(), err)
	}
}

func TestErrorsAndTimeout(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, args := range [][]string{{"watch", "--url", "https://evil.test/a/b/pull/1"}, {"watch", "--repo", "a/b", "--pr", "1", "--interval", "0s"}, {"watch", "--url", "https://github.com/a/b/pull/2", "--pr", "3"}, {"comments", "--repo", "a/b", "--pr", "1", "--auth", "none", "--since", "oops"}} {
		if code := exitCode(run(t.Context(), args, io.Discard, io.Discard)); code != 2 {
			t.Fatal(args, code)
		}
	}
	var out bytes.Buffer
	err := run(t.Context(), []string{"watch", "--repo", "a/b", "--pr", "1", "--auth", "none", "--local", "--timeout", "1ns"}, &out, io.Discard)
	if exitCode(err) != 8 || !strings.Contains(out.String(), `"type":"timeout"`) {
		t.Fatal(out.String(), err)
	}
	for err, want := range map[error]int{nil: 0, errors.New("broken"): 1, prw.ErrBlocked: 3, context.Canceled: 130} {
		if exitCode(err) != want {
			t.Fatal(err)
		}
	}
}

func FuzzPullURL(f *testing.F) {
	for _, s := range []string{"https://github.com/a/b/pull/123", "https://github.com/a/../pull/4", "https://github.com@evil.test/a/b/pull/1", "", "https://github.com/foo/bar/pull/1#note"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := parseURL(s)
		if err != nil {
			return
		}
		round, err := parseURL(got.URL())
		if err != nil || got != round || got.PR < 1 || strings.Count(got.Repo, "/") != 1 {
			t.Fatal(got, err)
		}
	})
}
