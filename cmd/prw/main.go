package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/darron/prw"
	"github.com/darron/prw/internal/cursor"
	"github.com/darron/prw/internal/daemon"
	"github.com/darron/prw/plugins/graphite"
)

const help = `Usage: prw <command> [options]

  watch        Stream JSONL until a blocker, merge, event or release
  comments     Show chronological reviews, conversation and inline comments
  config show  Print effective settings and paths as JSON
  daemon       Run or manage the shared watcher (prw daemon --help)
  ps [--json]  List attached watches without querying GitHub
  version      Print version and build revision

  prw watch --repo owner/repo --pr 42 --until merged --timeout 30m
  prw watch --url https://github.com/owner/repo/pull/42 --until release --workflow release.yml
  prw comments --repo owner/repo --pr 42 --json

Optional login service (choose one):
  brew services start prw   Homebrew
  prw daemon install        Direct download or source build

Run prw watch --help for options. Exit 0 for success, 3 for a blocker,
8 for timeout, 1 for runtime errors, 2 for usage, 130 for cancellation.
`

type usageError struct{ error }

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "prw:", err)
	}
	os.Exit(exitCode(err))
}

func exitCode(err error) int {
	var bad usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &bad):
		return 2
	case errors.Is(err, prw.ErrBlocked):
		return 3
	case errors.Is(err, context.DeadlineExceeded):
		return 8
	case errors.Is(err, context.Canceled):
		return 130
	default:
		return 1
	}
}

func plugin() *graphite.Plugin {
	var source graphite.Source
	if path := os.Getenv("PRW_GRAPHITE_DIR"); path != "" {
		source = graphite.Directory(path)
	}
	return graphite.New(source)
}

func run(ctx context.Context, args []string, out, diag io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := io.WriteString(out, help)
		return err
	}
	if args[0] == "config" {
		if len(args) < 2 || args[1] != "show" {
			return usageError{errors.New("usage: prw config show [watch flags]")}
		}
		return dispatch(ctx, "config", args[2:], out, diag)
	}
	return dispatch(ctx, args[0], args[1:], out, diag)
}

func dispatch(ctx context.Context, name string, args []string, out, diag io.Writer) error {
	if name == "version" || name == "--version" {
		if len(args) > 0 {
			return usageError{errors.New("version takes no arguments")}
		}
		return printVersion(out)
	}
	p, err := locations()
	if err != nil {
		return err
	}
	switch name {
	case "daemon":
		return daemonCmd(ctx, p, args, out, diag)
	case "ps":
		if len(args) > 1 || len(args) == 1 && args[0] != "--json" {
			return usageError{errors.New("usage: prw ps [--json]")}
		}
		rows, err := daemon.List(ctx, p.socket)
		if err != nil {
			return err
		}
		if len(args) > 0 {
			return json.NewEncoder(out).Encode(rows)
		}
		for _, v := range rows {
			if _, err := fmt.Fprintf(out, "%d\t%s\t%s\t%s\t%s\n", v.ID, v.URL(), v.Until, v.Status, v.Deadline.Format(time.RFC3339)); err != nil {
				return err
			}
		}
		return nil
	case "config", "watch", "comments":
	default:
		return usageError{fmt.Errorf("unknown command %q, see prw help", name)}
	}
	var s settings
	if err = s.resolve(ctx, name, args, p.config, diag); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return usageError{err}
	}
	if name == "config" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(s.show(p))
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	credential, err := token(ctx, s.auth)
	if err != nil {
		return err
	}
	if name == "comments" {
		return s.comments(ctx, prw.NewClient(credential), out)
	}
	return s.watch(ctx, p, credential, out, diag)
}

func (s settings) comments(ctx context.Context, c *prw.Client, out io.Writer) error {
	f := prw.Filter{Authors: s.authors, Exclude: s.exclude}
	if s.since != "" {
		t, err := time.Parse(time.RFC3339, s.since)
		if err != nil {
			return usageError{err}
		}
		f.Since = t
	}
	rows, err := c.Comments(ctx, s.Target, f)
	if err != nil {
		return err
	}
	if s.json {
		return json.NewEncoder(out).Encode(rows)
	}
	for _, e := range rows {
		where := ""
		if e.Path != "" {
			where = fmt.Sprintf(" %s:%d", e.Path, e.Line)
		}
		if _, err = fmt.Fprintf(out, "%s %s %s %s%s\n%s\n%s\n\n", e.TS.Format(time.RFC3339), e.Author, e.Type, e.State, where, e.URL, e.Body); err != nil {
			return err
		}
	}
	return nil
}

func (s settings) watch(ctx context.Context, p paths, credential string, out, diag io.Writer) error {
	store := cursor.Store{Path: filepath.Join(p.state, "cursors", strings.ToLower(s.Repo), fmt.Sprintf("%d-%s.json", s.PR, s.subscriber))}
	if s.fresh {
		if err := store.Save(prw.Update{Clear: true}); err != nil {
			return err
		}
	}
	resume, err := store.Load()
	if err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	req := daemon.Request{Options: s.Options, Token: credential, Deadline: deadline, Resume: resume, Graphite: s.graphite}
	if s.local {
		p.socket = ""
	}
	var provider prw.Provider
	if s.graphite {
		provider = plugin()
	}
	enc := json.NewEncoder(out)
	_, _ = fmt.Fprintf(diag, "watching %s until %s (%s)\n", s.URL(), s.Until, s.timeout)
	lastURL := s.URL()
	err = daemon.Watch(ctx, p.socket, req, provider, func(u prw.Update) error {
		if u.Status != "" {
			_, _ = fmt.Fprintln(diag, u.Status)
		}
		if e := u.Event; e != nil {
			if err := enc.Encode(e); err != nil {
				return err
			}
			lastURL = e.URL
			_, _ = fmt.Fprintln(diag, e.Type, lastURL)
		}
		return store.Save(u)
	})
	if errors.Is(err, context.DeadlineExceeded) {
		if writeErr := enc.Encode(prw.Event{Target: s.Target, Type: "timeout", TS: time.Now().UTC(), URL: lastURL}); writeErr != nil {
			return writeErr
		}
	}
	if err != nil {
		return fmt.Errorf("%w (%s)", err, lastURL)
	}
	_, _ = fmt.Fprintln(diag, "done", lastURL)
	return nil
}
