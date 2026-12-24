package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darron/prw"
	"go.yaml.in/yaml/v3"
)

type paths struct{ config, socket, state string }

func locations() (paths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return paths{}, err
	}
	xdg := func(key, fallback string) string {
		base := os.Getenv("XDG_" + key)
		if !filepath.IsAbs(base) {
			base = filepath.Join(home, fallback)
		}
		return filepath.Join(base, "prw")
	}
	state := xdg("STATE_HOME", ".local/state")
	return paths{filepath.Join(xdg("CONFIG_HOME", ".config"), "config.yaml"), socketPath(state), state}, nil
}

func socketPath(state string) string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(d) {
		return filepath.Join(d, "prw", "daemon.sock")
	}
	return filepath.Join(state, "daemon.sock")
}

type settings struct {
	prw.Options
	timeout                      time.Duration
	graphite, local, fresh, json bool
	url, auth, subscriber        string
	authors, exclude             []string
	since                        string
}

func split(value string) []string {
	out := []string{}
	for _, s := range strings.Split(value, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type csvList []string

func (l *csvList) String() string     { return strings.Join(*l, ",") }
func (l *csvList) Set(v string) error { *l = split(v); return nil }

func (s *settings) flags(name string, out io.Writer) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(out)
	f.Usage = func() {
		_, _ = fmt.Fprintf(out, "Usage: prw %s --repo owner/repo --pr N | --url URL [options]\n", name)
		f.PrintDefaults()
	}
	list := func(key, usage string, p *[]string) {
		f.Var((*csvList)(p), key, usage)
	}
	f.StringVar(&s.Repo, "repo", "", "GitHub owner/repo (default from gh)")
	f.IntVar(&s.PR, "pr", 0, "pull request number")
	f.StringVar(&s.url, "url", "", "GitHub pull request URL")
	f.StringVar(&s.auth, "auth", "auto", "auto, gh, token or none")
	f.DurationVar(&s.timeout, "timeout", 30*time.Minute, "total deadline including release")
	if name == "comments" {
		f.BoolVar(&s.json, "json", false, "print a JSON array")
		f.StringVar(&s.since, "since", "", "inclusive RFC3339 cutoff")
		list("author", "include these logins (comma separated)", &s.authors)
		list("exclude-author", "exclude these logins (comma separated)", &s.exclude)
	}
	f.StringVar(&s.Until, "until", s.Until, "event, merged or release")
	f.BoolVar(&s.Follow, "follow", false, "keep watching after recoverable blockers")
	f.BoolVar(&s.AllowDraft, "allow-draft", false, "allow draft PRs")
	f.BoolVar(&s.NoChecks, "no-checks", false, "skip head check runs")
	f.BoolVar(&s.graphite, "graphite", false, "enable Graphite queue signals")
	f.BoolVar(&s.local, "local", false, "bypass the daemon")
	f.BoolVar(&s.fresh, "fresh", false, "discard this subscriber's saved cursor")
	f.StringVar(&s.subscriber, "subscriber", "default", "independent replay cursor name")
	f.DurationVar(&s.Interval, "interval", s.Interval, "PR, reviews, checks and release polling")
	f.DurationVar(&s.CommentInterval, "comment-interval", s.CommentInterval, "conversation and inline polling")
	f.StringVar(&s.TagPrefix, "tag-prefix", s.TagPrefix, "release tag prefix")
	f.StringVar(&s.Workflow, "workflow", "", "workflow ID or filename (empty for tag only)")
	list("block-labels", "comma separated, empty clears", &s.BlockLabels)
	list("bots", "comma separated bot logins treated as progress", &s.Bots)
	list("block-signals", "comma separated provider event types that block", &s.BlockSignals)
	return f
}

func parseURL(raw string) (prw.Target, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
		return prw.Target{}, errors.New("expected https://github.com/owner/repo/pull/N")
	}
	parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return prw.Target{}, errors.New("expected /owner/repo/pull/N")
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil {
		return prw.Target{}, errors.New("invalid PR number")
	}
	t := prw.Target{Repo: parts[0] + "/" + parts[1], PR: n}
	return t, t.Validate()
}

type values map[string]string

func yamlSettings(raw map[string]any) (values, error) {
	out := values{}
	for k, v := range raw {
		key := strings.ReplaceAll(k, "_", "-")
		if _, ok := out[key]; ok {
			return nil, fmt.Errorf("duplicate setting %q", key)
		}
		switch x := v.(type) {
		case []any:
			if key != "bots" && key != "block-labels" && key != "block-signals" {
				return nil, fmt.Errorf("unexpected list for %s", k)
			}
			var names []string
			for _, item := range x {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("expected strings for %s", k)
				}
				names = append(names, s)
			}
			out[key] = strings.Join(names, ",")
		case string, int, bool:
			out[key] = fmt.Sprint(x)
		default:
			return nil, fmt.Errorf("invalid value for %q", k)
		}
	}
	return out, nil
}

func readConfig(path string) (values, map[string]values, error) {
	var file struct {
		Repos map[string]map[string]any `yaml:"repos"`
		Top   map[string]any            `yaml:",inline"`
	}
	data, err := os.ReadFile(path) // #nosec G304 -- fixed config filename under the user XDG directory.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if err = yaml.Unmarshal(data, &file); err != nil {
		return nil, nil, err
	}
	repos := map[string]values{}
	for repo, item := range file.Repos {
		key := strings.ToLower(repo)
		if (prw.Target{Repo: key, PR: 1}).Validate() != nil || repos[key] != nil {
			return nil, nil, fmt.Errorf("invalid or duplicate repo %q", repo)
		}
		vals, err := yamlSettings(item)
		if err != nil {
			return nil, nil, err
		}
		for _, k := range []string{"repo", "url"} {
			if _, ok := vals[k]; ok {
				return nil, nil, fmt.Errorf("repo settings cannot override %s", k)
			}
		}
		repos[key] = vals
	}
	top, err := yamlSettings(file.Top)
	return top, repos, err
}

func (s *settings) resolve(ctx context.Context, name string, args []string, path string, out io.Writer) error {
	s.Options = prw.Defaults(prw.Target{})
	f := s.flags(name, out)
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	top, repos, err := readConfig(path)
	if err != nil {
		return err
	}
	env, cli := values{}, values{}
	f.VisitAll(func(x *flag.Flag) {
		if v, ok := os.LookupEnv("PRW_" + strings.ToUpper(strings.ReplaceAll(x.Name, "-", "_"))); ok {
			env[x.Name] = v
		}
	})
	f.Visit(func(x *flag.Flag) { cli[x.Name] = x.Value.String() })
	repo := ""
	for _, layer := range []values{top, env, cli} {
		raw, hasURL := layer["url"]
		r, hasRepo := layer["repo"]
		if hasURL {
			if _, ok := layer["pr"]; ok || hasRepo {
				return errors.New("use --url or --repo/--pr, not both")
			}
			t, err := parseURL(raw)
			if err != nil {
				return err
			}
			r, hasRepo = t.Repo, true
			layer["pr"] = strconv.Itoa(t.PR)
			delete(layer, "url")
		}
		if hasRepo {
			repo = r
		}
	}
	if repo == "" {
		b, err := exec.CommandContext(ctx, "gh", "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner").Output()
		if err != nil {
			return errors.New("cannot infer repository with gh, supply --repo or --url")
		}
		repo = strings.TrimSpace(string(b))
	}
	for _, layer := range []values{top, repos[strings.ToLower(repo)], env, cli} {
		for k, v := range layer {
			if err = f.Set(k, v); err != nil {
				return fmt.Errorf("setting %s: %w", k, err)
			}
		}
	}
	s.Repo = repo
	if s.timeout <= 0 {
		return errors.New("timeout must be positive")
	}
	if s.auth != "auto" && s.auth != "gh" && s.auth != "token" && s.auth != "none" {
		return errors.New("auth must be auto, gh, token or none")
	}
	if !filepath.IsLocal(s.subscriber) || strings.Contains(s.subscriber, "/") || s.subscriber == "." {
		return errors.New("invalid subscriber name")
	}
	return s.Validate()
}

func (s settings) show(p paths) map[string]any {
	return map[string]any{
		"config":           p.config,
		"socket":           p.socket,
		"state":            p.state,
		"repo":             s.Repo,
		"pr":               s.PR,
		"auth":             s.auth,
		"until":            s.Until,
		"timeout":          s.timeout.String(),
		"interval":         s.Interval.String(),
		"comment_interval": s.CommentInterval.String(),
		"follow":           s.Follow,
		"allow_draft":      s.AllowDraft,
		"no_checks":        s.NoChecks,
		"bots":             s.Bots,
		"block_labels":     s.BlockLabels,
		"graphite":         s.graphite,
		"block_signals":    s.BlockSignals,
		"tag_prefix":       s.TagPrefix,
		"workflow":         s.Workflow,
		"local":            s.local,
		"fresh":            s.fresh,
		"subscriber":       s.subscriber,
	}
}

func token(ctx context.Context, auth string) (string, error) {
	if auth == "none" {
		return "", nil
	}
	if auth != "gh" {
		for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
			if v := os.Getenv(key); v != "" {
				return v, nil
			}
		}
		if auth == "token" {
			return "", errors.New("set GH_TOKEN or GITHUB_TOKEN")
		}
	}
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com")
	cmd.Env = cmd.Environ()
	for i := len(cmd.Env) - 1; i >= 0; i-- {
		if strings.HasPrefix(cmd.Env[i], "GH_TOKEN=") || strings.HasPrefix(cmd.Env[i], "GITHUB_TOKEN=") {
			cmd.Env = append(cmd.Env[:i], cmd.Env[i+1:]...)
		}
	}
	b, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil && auth == "gh" {
		return "", errors.New("gh auth token failed, run gh auth login")
	}
	if err != nil {
		return "", nil //nolint:nilerr // Auto mode supports anonymous public reads.
	}
	return strings.TrimSpace(string(b)), nil
}
