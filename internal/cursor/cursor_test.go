package cursor

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/darron/prw"
)

func TestConcurrentDeltasExpiryAndClear(t *testing.T) {
	store := Store{Path: filepath.Join(t.TempDir(), "state", "pr.json")}
	var group sync.WaitGroup
	for i := range 25 {
		group.Go(func() {
			key := fmt.Sprintf("comment:%d", i)
			if err := store.Save(prw.Update{Set: prw.Cursor{key: "read", "!draft": "yes"}}); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	got, err := store.Load()
	if err != nil || len(got) != 25 || got["!draft"] != "" {
		t.Fatal(got, err)
	}
	info, err := os.Stat(store.Path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	old := time.Now().Add(-73 * time.Hour)
	if err = os.Chtimes(store.Path, old, old); err != nil {
		t.Fatal(err)
	}
	if got, err = store.Load(); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	if err = store.Save(prw.Update{Clear: true}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(store.Path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
