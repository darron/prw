// Package cursor coordinates replay across attached CLI processes.
package cursor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/darron/prw"
)

// Store holds one subscriber's replay data. Concurrent processes each
// retain their in-memory view but merge only delivered deltas under flock.
type Store struct{ Path string }

func (s Store) Load() (prw.Cursor, error) {
	info, err := os.Stat(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return prw.Cursor{}, nil
	}
	if err != nil {
		return nil, err
	}
	if time.Since(info.ModTime()) > 72*time.Hour {
		return prw.Cursor{}, nil
	}
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return prw.Cursor{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := prw.Cursor{}
	if err = json.Unmarshal(data, &out); err != nil || out == nil {
		return nil, fmt.Errorf("invalid cursor %s, use --fresh", s.Path)
	}
	return out, nil
}

func (s Store) Save(u prw.Update) error {
	delta := prw.Cursor{}
	for k, v := range u.Set {
		if !strings.HasPrefix(k, "!") {
			delta[k] = v
		}
	}
	if len(delta) == 0 && !u.Clear {
		return nil
	}
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(s.Path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if u.Clear {
		err = os.Remove(s.Path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	current, err := s.Load()
	if err != nil {
		return err
	}
	current.Apply(prw.Update{Set: delta})
	f, err := os.CreateTemp(dir, ".cursor-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(current)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), s.Path)
}
