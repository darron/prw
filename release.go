package prw

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

type tag struct {
	Name   string
	Commit struct{ SHA string }
}

type run struct {
	ID                       int64
	WorkflowID               int64  `json:"workflow_id"`
	Attempt                  int    `json:"run_attempt"`
	SHA                      string `json:"head_sha"`
	Branch                   string `json:"head_branch"`
	URL                      string `json:"html_url"`
	Path, Status, Conclusion string
}

func (w *watcher) release(sha string) error {
	// Repository tags expose the target commit for both lightweight and
	// annotated tags. Never compare an annotated tag object's own SHA.
	name := w.seen["!tag"]
	if name == "" {
		tags, err := list[tag](w.ctx, w.Client, "/repos/"+w.Repo+"/tags", "")
		if err != nil {
			return err
		}
		for _, t := range tags {
			if strings.HasPrefix(t.Name, w.TagPrefix) && t.Commit.SHA == sha {
				name = t.Name
				break
			}
		}
		if name == "" {
			return nil
		}
		e := Event{Type: "tag_created", Tag: name, MergeSHA: sha, URL: w.tagURL(name)}
		if err = w.emit(e, Cursor{"!tag": name}, false); err != nil {
			return err
		}
	}
	if w.Workflow == "" {
		return w.emit(Event{Type: "tag_ready", Tag: name, MergeSHA: sha, URL: w.tagURL(name)}, nil, true)
	}
	path := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs?head_sha=%s", w.Repo, w.Workflow, url.QueryEscape(sha))
	runs, err := list[run](w.ctx, w.Client, path, "workflow_runs")
	if err != nil {
		return err
	}
	var newest run
	for _, r := range runs {
		if r.SHA != sha || r.Branch != name {
			continue
		}
		if strconv.FormatInt(r.WorkflowID, 10) != w.Workflow && r.Path != ".github/workflows/"+w.Workflow {
			continue
		}
		if r.ID > newest.ID || r.ID == newest.ID && r.Attempt > newest.Attempt {
			newest = r
		}
	}
	if newest.ID == 0 || newest.Status != "completed" {
		return nil
	}
	e := Event{Type: "release_succeeded", ID: fmt.Sprintf("run:%d:%d", newest.ID, newest.Attempt), Workflow: w.Workflow, Attempt: newest.Attempt, URL: newest.URL, Tag: name, MergeSHA: sha, State: newest.Conclusion}
	if newest.Conclusion != "success" {
		e.Type = "release_failed"
		e.Blocker = true
	}
	return w.emit(e, nil, true)
}

func (w *watcher) tagURL(name string) string {
	return "https://github.com/" + w.Repo + "/releases/tag/" + url.PathEscape(name)
}
