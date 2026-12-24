package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/darron/prw"
	"github.com/darron/prw/internal/daemon"
	"github.com/darron/prw/internal/service"
)

// A separate test build can exercise launchd under a disposable label.
var serviceLabel = service.Label

const daemonHelp = `Usage: prw daemon [command]

  install          Install or update the user service and verify startup
  uninstall        Stop and remove the user service, keeping logs and cursors
  start            Start the installed service
  stop             Stop it until started again or the next login
  restart          Restart and wait for the private socket
  status [--json]  Show installation, health, version and paths
  logs [-n N] [-f] Show the last N log lines (default 50), optionally follow
  run              Run in the foreground (same as prw daemon)

With Homebrew, use brew services start prw and brew services stop prw.
For a direct download or source build, use prw daemon install once per user.
Use only one service manager.
Run prw ps to see active watches.
`

func daemonCmd(ctx context.Context, p paths, args []string, out, diag io.Writer) error {
	action := "run"
	if len(args) > 0 {
		action, args = args[0], args[1:]
	}
	if action == "help" || action == "--help" || action == "-h" {
		_, err := io.WriteString(out, daemonHelp)
		return err
	}
	flags := flag.NewFlagSet("daemon "+action, flag.ContinueOnError)
	flags.SetOutput(diag)
	flags.Usage = func() { _, _ = io.WriteString(diag, daemonHelp) }
	var manager string
	var asJSON, follow bool
	var lines int
	switch action {
	case "run":
		flags.StringVar(&manager, "service", "", "service manager")
	case "status":
		flags.BoolVar(&asJSON, "json", false, "JSON output")
	case "logs":
		flags.IntVar(&lines, "n", 50, "last N lines")
		flags.IntVar(&lines, "lines", 50, "last N lines")
		flags.BoolVar(&follow, "f", false, "follow output")
		flags.BoolVar(&follow, "follow", false, "follow output")
	case "install", "uninstall", "start", "stop", "restart":
	default:
		return usageError{fmt.Errorf("unknown daemon command %q, see prw daemon --help", action)}
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return usageError{err}
	}
	if flags.NArg() != 0 || lines < 0 {
		return usageError{errors.New("invalid arguments, see prw daemon --help")}
	}
	switch action {
	case "run":
		return runDaemon(ctx, p, manager, diag)
	case "logs":
		return service.Logs(ctx, p.state, lines, follow, out, diag)
	}
	m, err := service.New(p.socket, p.state, p.config, serviceLabel)
	if err != nil {
		return err
	}
	if action != "status" {
		if err = m.Change(ctx, action); err != nil {
			return err
		}
	}
	s, err := m.Status(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(s)
	}
	installed := "not installed"
	if s.Installed {
		installed = "installed"
	}
	health := "stopped"
	if s.Running {
		health = fmt.Sprintf("running via %s (pid %d, v%s, %d watches)", s.Manager, s.PID, s.Version, s.Watches)
	}
	if _, err = fmt.Fprintf(out, "Daemon: %s\nService: %s %s\nFile: %s\nSocket: %s\nLog: %s\n", health, s.Service, installed, s.File, s.Socket, s.Log); err != nil {
		return err
	}
	if action == "install" {
		_, err = fmt.Fprintln(out, "Check watches with prw ps")
	}
	return err
}

func runDaemon(ctx context.Context, p paths, manager string, diag io.Writer) error {
	srv := daemon.Server{Manager: manager, Graphite: plugin()}
	if manager == "" {
		srv.Ready = func() { _, _ = fmt.Fprintln(diag, "listening on", p.socket) }
		return srv.Serve(ctx, p.socket)
	}
	if manager != "launchd" && manager != "systemd" && manager != "homebrew" {
		return usageError{errors.New("invalid daemon service manager")}
	}
	logger, closer, err := service.OpenLog(p.state)
	if err != nil {
		return err
	}
	defer func() { _ = closer.Close() }()
	logger.Printf("starting v%s via %s", prw.Version, manager)
	srv.Ready = func() { logger.Printf("listening on %s", p.socket) }
	err = srv.Serve(ctx, p.socket)
	if err != nil {
		logger.Printf("failed: %v", err)
	} else {
		logger.Print("stopped")
	}
	return err
}
