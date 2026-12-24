package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/darron/prw/internal/daemon"
)

type Manager struct {
	kind, domain, label, file, socket, state string
	brew                                     []string
	command                                  func(context.Context, string, ...string) error
	probe                                    func(context.Context, string) (daemon.Health, error)
}

type Status struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Service   string `json:"service"`
	File      string `json:"file"`
	Socket    string `json:"socket"`
	Log       string `json:"log"`
	daemon.Health
}

func (m *Manager) Status(ctx context.Context) (Status, error) {
	s := Status{Service: m.kind, File: m.file, Socket: m.socket, Log: LogPath(m.state)}
	data, err := m.read()
	if err != nil {
		return s, err
	}
	s.Installed = data != nil
	h, err := m.probe(ctx, m.socket)
	if err != nil {
		return s, err
	}
	s.Health = h
	s.Running = h.PID > 0
	return s, nil
}

func probeSocket(ctx context.Context, socket string) (daemon.Health, error) {
	h, err := daemon.Probe(ctx, socket)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return daemon.Health{}, nil
	}
	return h, err
}

func runCommand(ctx context.Context, program string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...) // #nosec G204 -- fixed launchctl/systemctl executable and subcommands.
	var diag bytes.Buffer
	cmd.Stderr = &diag
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s %s: %w %s", program, strings.Join(args, " "), err, strings.TrimSpace(diag.String()))
	}
	return nil
}

func (m *Manager) systemctl(ctx context.Context, args ...string) error {
	return m.command(ctx, "systemctl", append([]string{"--user"}, args...)...)
}

func (m *Manager) loaded(ctx context.Context) (bool, error) {
	var err error
	if m.kind == "launchd" {
		err = m.command(ctx, "launchctl", "print", m.domain+"/"+m.label)
	} else {
		err = m.systemctl(ctx, "is-active", "--quiet", filepath.Base(m.file))
	}
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code := exit.ExitCode()
		if (m.kind == "launchd" && code == 113) || (m.kind == "systemd" && (code == 3 || code == 4)) {
			return false, nil
		}
	}
	return false, err
}

func (m *Manager) launch(ctx context.Context, install bool) error {
	if m.kind == "launchd" {
		if err := m.command(ctx, "launchctl", "bootstrap", m.domain, m.file); err != nil {
			return err
		}
	} else {
		unit := filepath.Base(m.file)
		if install {
			if err := m.systemctl(ctx, "daemon-reload"); err != nil {
				return err
			}
			if err := m.systemctl(ctx, "enable", "--now", unit); err != nil {
				return err
			}
		} else if err := m.systemctl(ctx, "start", unit); err != nil {
			return err
		}
	}
	return m.wait(ctx, true)
}

func (m *Manager) wait(ctx context.Context, wantRunning bool) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		h, err := m.probe(ctx, m.socket)
		if err == nil {
			if h.PID != 0 && h.Manager != m.kind {
				return conflict(h.Manager)
			}
			if (h.PID != 0) == wantRunning {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err()
			}
			return fmt.Errorf("%s did not reach requested state on %s, check prw daemon logs", m.kind, m.socket)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func conflict(owner string) error {
	if owner == "homebrew" {
		return errors.New("this daemon is managed by Homebrew, use brew services stop prw first")
	}
	return fmt.Errorf("%s already owns this socket, stop it before changing services", owner)
}

func (m *Manager) stop(ctx context.Context, loaded, remove bool) error {
	if m.kind == "systemd" && remove {
		if err := m.systemctl(ctx, "disable", "--now", filepath.Base(m.file)); err != nil {
			return err
		}
	} else if loaded {
		if m.kind == "launchd" {
			if err := m.command(ctx, "launchctl", "bootout", m.domain+"/"+m.label); err != nil {
				return err
			}
		} else if err := m.systemctl(ctx, "stop", filepath.Base(m.file)); err != nil {
			return err
		}
	}
	return m.wait(ctx, false)
}

func (m *Manager) remove() error {
	if _, err := m.read(); err != nil {
		return err
	}
	if err := os.Remove(m.file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Change serializes updates and checks both service ownership and socket health.
func (m *Manager) Change(ctx context.Context, action string) error {
	if err := os.MkdirAll(m.state, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(m.state, "service.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another service change is in progress: %w", err)
	}
	old, err := m.read()
	if err != nil {
		return err
	}
	h, err := m.probe(ctx, m.socket)
	if err != nil {
		return err
	}
	if h.PID > 0 && h.Manager != m.kind {
		return conflict(h.Manager)
	}
	if old == nil && (action == "uninstall" || action == "stop") {
		return nil
	}
	if old == nil && action != "install" {
		return errors.New("service missing, run prw daemon install")
	}
	if action != "stop" && action != "uninstall" {
		for _, path := range m.brew {
			if _, err = os.Lstat(path); err == nil {
				return conflict("homebrew")
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	loaded, err := m.loaded(ctx)
	if err != nil {
		return err
	}
	if old == nil && loaded {
		return fmt.Errorf("%s job already exists outside prw, refusing to replace it", m.kind)
	}
	if !loaded && h.PID > 0 {
		return errors.New("daemon is active outside this service, check prw daemon status")
	}
	switch action {
	case "install":
		bin, err := executable()
		if err != nil {
			return err
		}
		next, err := m.definition(bin)
		if err != nil {
			return err
		}
		if loaded && h.PID > 0 && bytes.Equal(old, next) {
			if m.kind == "systemd" {
				return m.systemctl(ctx, "enable", filepath.Base(m.file))
			}
			return nil
		}
		if loaded {
			if err = m.stop(ctx, true, false); err != nil {
				return err
			}
		}
		if err = m.write(next); err == nil {
			err = m.launch(ctx, true)
		}
		if err == nil {
			return nil
		}
		// A failed bootstrap must not leave a crash-looping job at login.
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		if restoreErr := m.rollback(rollback, old, loaded); restoreErr != nil {
			return errors.Join(err, fmt.Errorf("rollback: %w", restoreErr))
		}
		return err
	case "start", "restart":
		if action == "start" && loaded && h.PID > 0 {
			return nil
		}
		if loaded {
			if err = m.stop(ctx, true, false); err != nil {
				return err
			}
		}
		return m.launch(ctx, false)
	case "stop":
		return m.stop(ctx, loaded, false)
	case "uninstall":
		if err = m.stop(ctx, loaded, true); err != nil {
			return err
		}
		if err = m.remove(); err != nil {
			return err
		}
		if m.kind == "systemd" {
			return m.systemctl(ctx, "daemon-reload")
		}
		return nil
	default:
		return errors.New("unknown service action")
	}
}

func (m *Manager) rollback(ctx context.Context, old []byte, wasLoaded bool) error {
	loaded, err := m.loaded(ctx)
	if err != nil {
		return err
	}
	if err = m.stop(ctx, loaded, old == nil); err != nil {
		return err
	}
	if old == nil {
		if err = m.remove(); err != nil {
			return err
		}
	} else {
		if err = m.write(old); err != nil {
			return err
		}
		if wasLoaded {
			return m.launch(ctx, true)
		}
	}
	if m.kind == "systemd" {
		return m.systemctl(ctx, "daemon-reload")
	}
	return nil
}
