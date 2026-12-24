package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darron/prw/internal/daemon"
)

type supervisor struct {
	active   bool
	starts   int
	calls    []string
	failNext bool
}

func fixture(t *testing.T, kind string) (*Manager, *supervisor) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GH_TOKEN", "test-token-never-store")
	t.Setenv("PRW_GRAPHITE_DIR", "/tmp/queue & prw")
	s := &supervisor{}
	m := &Manager{kind: kind, domain: "gui/501", label: Label, state: filepath.Join(root, "state", "prw"), socket: filepath.Join(root, "run", "prw", "daemon.sock"), file: filepath.Join(root, "prw.service")}
	m.probe = func(context.Context, string) (daemon.Health, error) {
		if !s.active {
			return daemon.Health{}, nil
		}
		return daemon.Health{Manager: kind, PID: s.starts + 1, Version: "test"}, nil
	}
	m.command = func(ctx context.Context, program string, args ...string) error {
		s.calls = append(s.calls, program+" "+strings.Join(args, " "))
		op := args[0]
		if program == "systemctl" {
			if op != "--user" {
				t.Fatal("system service requested")
			}
			op = args[1]
		}
		switch op {
		case "is-active", "print":
			if !s.active {
				if op == "print" {
					return exec.CommandContext(ctx, "sh", "-c", "exit 113").Run()
				}
				return exec.CommandContext(ctx, "sh", "-c", "exit 3").Run()
			}
		case "bootstrap", "enable", "start":
			if s.failNext {
				s.failNext = false
				return errors.New("bootstrap error")
			}
			if !s.active {
				s.starts++
			}
			s.active = true
		case "disable", "bootout", "stop":
			s.active = false
		case "daemon-reload":
		default:
			t.Fatal("unexpected supervisor command", args)
		}
		return nil
	}
	return m, s
}

func TestLifecycleAndRollback(t *testing.T) {
	for _, kind := range []string{"launchd", "systemd"} {
		t.Run(kind, func(t *testing.T) {
			m, s := fixture(t, kind)
			change := func(action string) {
				t.Helper()
				if err := m.Change(t.Context(), action); err != nil {
					t.Fatal(action, err)
				}
			}
			if err := m.Change(t.Context(), "start"); err == nil {
				t.Fatal("start accepted missing service")
			}
			change("install")
			orig, err := m.read()
			if err != nil || len(orig) == 0 || bytes.Contains(orig, []byte("test-token")) {
				t.Fatalf("service definition: %v %s", err, orig)
			}
			if kind == "systemd" {
				if !bytes.Contains(orig, []byte("Restart=on-failure")) || !slices.Contains(s.calls, "systemctl --user enable --now prw.service") {
					t.Fatal(s.calls, string(orig))
				}
			} else if !bytes.Contains(orig, []byte("queue &amp; prw")) || !slices.Contains(s.calls, "launchctl bootstrap gui/501 "+m.file) {
				t.Fatal(s.calls, string(orig))
			}
			change("install")
			change("start")
			if s.starts != 1 {
				t.Fatal("redundant start", s.calls)
			}
			change("restart")
			if s.starts != 2 {
				t.Fatal("missing restart", s.calls)
			}
			t.Setenv("PRW_GRAPHITE_DIR", "/tmp/new")
			s.failNext = true
			if err = m.Change(t.Context(), "install"); err == nil || !strings.Contains(err.Error(), "bootstrap error") {
				t.Fatal(err)
			}
			restored, err := m.read()
			if err != nil || !bytes.Equal(orig, restored) || !s.active {
				t.Fatal("rollback failed", s.calls, err)
			}
			change("install")
			updated, err := m.read()
			if err != nil || !bytes.Contains(updated, []byte("/tmp/new")) {
				t.Fatal(err, string(updated))
			}
			change("stop")
			change("stop")
			status, err := m.Status(t.Context())
			if err != nil || !status.Installed || status.Running {
				t.Fatal(status, err)
			}
			change("start")
			change("uninstall")
			change("uninstall")
			if _, err = os.Stat(m.file); !errors.Is(err, os.ErrNotExist) || s.active {
				t.Fatal(s.calls, err)
			}
			if kind == "systemd" && !slices.Contains(s.calls, "systemctl --user disable --now prw.service") {
				t.Fatal(s.calls)
			}
		})
	}
}

func TestFailedFirstInstallLeavesNoService(t *testing.T) {
	m, s := fixture(t, "launchd")
	s.failNext = true
	if err := m.Change(t.Context(), "install"); err == nil {
		t.Fatal("expected launch failure")
	}
	if _, err := os.Stat(m.file); !errors.Is(err, os.ErrNotExist) || s.active {
		t.Fatal(err)
	}
}

func TestOwnershipAndConflicts(t *testing.T) {
	m, s := fixture(t, "launchd")
	other := filepath.Join(t.TempDir(), "custom.plist")
	if err := os.WriteFile(other, []byte("hand written"), 0600); err != nil {
		t.Fatal(err)
	}
	m.brew = []string{other}
	if err := m.Change(t.Context(), "install"); err == nil || !strings.Contains(err.Error(), "brew services") {
		t.Fatal(err)
	}
	m.brew = nil
	if err := os.Symlink(other, m.file); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"install", "uninstall"} {
		if err := m.Change(t.Context(), action); err == nil {
			t.Fatal(action)
		}
	}
	if err := os.Remove(m.file); err != nil {
		t.Fatal(err)
	}
	if err := m.write([]byte("hand written")); err != nil {
		t.Fatal(err)
	}
	if err := m.Change(t.Context(), "uninstall"); err == nil {
		t.Fatal("deleted custom definition")
	}
	if len(s.calls) != 0 {
		t.Fatal(s.calls)
	}
	if err := os.Remove(m.file); err != nil {
		t.Fatal(err)
	}
	m.probe = func(context.Context, string) (daemon.Health, error) {
		return daemon.Health{Manager: "foreground", PID: 100}, nil
	}
	if err := m.Change(t.Context(), "install"); err == nil || !strings.Contains(err.Error(), "foreground") {
		t.Fatal(err)
	}
	if len(s.calls) != 0 {
		t.Fatal(s.calls)
	}
}

func TestDefinitionEscaping(t *testing.T) {
	m, _ := fixture(t, "systemd")
	bin := filepath.Join(t.TempDir(), `prw "name" 100%\path`)
	if err := os.WriteFile(bin, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := m.definition(bin)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(a), `prw \"name\" 100%%\\path" daemon run --service systemd`) {
		t.Fatal(string(a))
	}
	if err = os.WriteFile(bin, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := m.definition(bin)
	if err != nil || bytes.Equal(a, b) {
		t.Fatal("did not detect executable replacement", err)
	}
	if err = m.write(append(b, []byte("# custom changes")...)); err != nil {
		t.Fatal(err)
	}
	if _, err = m.read(); err == nil {
		t.Fatal("accepted modified unit")
	}
}

func TestLogRotationAndTail(t *testing.T) {
	dir := t.TempDir()
	path := LogPath(dir)
	if err := os.WriteFile(path, make([]byte, 1<<20), 0600); err != nil {
		t.Fatal(err)
	}
	logger, closer, err := OpenLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	logger.Print("first")
	logger.Print("second")
	if err = closer.Close(); err != nil {
		t.Fatal(err)
	}
	if old, err := os.Stat(path + ".1"); err != nil || old.Size() != 1<<20 {
		t.Fatal(old, err)
	}
	var out bytes.Buffer
	if err = Logs(t.Context(), dir, 1, false, &out, io.Discard); err != nil || !strings.Contains(out.String(), "second") || strings.Contains(out.String(), "first") {
		t.Fatal(out.String(), err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(path+".1", path); err != nil {
		t.Fatal(err)
	}
	if _, _, err = OpenLog(dir); err == nil {
		t.Fatal("followed symlink")
	}
}

// Exercise the real systemd parser when available, including on Linux CI.
func TestSystemdUnitSyntax(t *testing.T) {
	if _, err := exec.LookPath("systemd-analyze"); err != nil {
		t.Skip("systemd-analyze unavailable")
	}
	m, _ := fixture(t, "systemd")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := m.definition(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.write(body); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "systemd-analyze", "--man=no", "verify", "./prw.service")
	cmd.Dir = filepath.Dir(m.file)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}
