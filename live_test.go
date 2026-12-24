//go:build live

package prw

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"
)

// This opt-in compatibility check starts at a known annotated tag's
// target commit. The release did not require a PR, so exercise only the
// post-merge API path. A rerun upstream may change the expected outcome.
func TestLiveAnnotatedTagAndWorkflow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c := NewClient(os.Getenv("GH_TOKEN"))
	const sha = "19bf8757e1f557c36fe074eb947b44d443af3016"
	var ref struct{ Object struct{ Type, SHA string } }
	if err := c.get(ctx, "/repos/go-task/task/git/ref/tags/v3.55.0", &ref); err != nil {
		t.Fatal(err)
	}
	if ref.Object.Type != "tag" || ref.Object.SHA == sha {
		t.Fatal("expected an annotated tag")
	}
	for _, wf := range []string{"ci.yml", "release.yml"} {
		o := Defaults(Target{Repo: "go-task/task", PR: 1})
		o.Until = "release"
		o.Workflow = wf
		o.TagPrefix = "v3.55.0"
		var got []string
		w := watcher{Client: c, Options: o, ctx: ctx, seen: Cursor{}, send: func(u Update) error {
			if u.Event != nil {
				if u.Event.Tag != "v3.55.0" || u.Event.MergeSHA != sha {
					t.Errorf("wrong tag or SHA: %+v", u.Event)
				}
				got = append(got, u.Event.Type)
			}
			return nil
		}}
		err := w.release(sha)
		want, stop := "release_succeeded", errReached
		if wf == "release.yml" {
			want, stop = "release_failed", ErrBlocked
		}
		if !errors.Is(err, stop) || !slices.Equal(got, []string{"tag_created", want}) {
			t.Fatal(wf, got, err)
		}
	}
}
