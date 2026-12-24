package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func LogPath(state string) string { return filepath.Join(state, "daemon.log") }

// OpenLog rotates at startup. Only service lifecycle diagnostics are written.
func OpenLog(state string) (*log.Logger, io.Closer, error) {
	if err := os.MkdirAll(state, 0700); err != nil {
		return nil, nil, err
	}
	path := LogPath(state)
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, nil, fmt.Errorf("expected a regular log file at %s", path)
		}
		if info.Size() >= 1<<20 {
			if err = os.Rename(path, path+".1"); err != nil {
				return nil, nil, err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600) // #nosec G304 -- fixed user log path, symlinks rejected.
	if err != nil {
		return nil, nil, err
	}
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return log.New(f, fmt.Sprintf("prw[%d] ", os.Getpid()), log.LstdFlags|log.LUTC), f, nil
}

func Logs(ctx context.Context, state string, n int, follow bool, out, diag io.Writer) error {
	path := LogPath(state)
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("no managed daemon log: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular daemon log")
	}
	args := []string{"-n", strconv.Itoa(n)}
	if follow {
		args = append(args, "-F")
	}
	cmd := exec.CommandContext(ctx, "tail", append(args, path)...) // #nosec G204 -- fixed arguments and absolute state path.
	cmd.Stdout = out
	cmd.Stderr = diag
	err = cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
