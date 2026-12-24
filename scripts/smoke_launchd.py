#!/usr/bin/env python3
"""Exercise a real macOS GUI LaunchAgent using a disposable label and home."""

import json
import os
import plistlib
import re
import signal
import subprocess
import sys
import tempfile
import time
import uuid
from pathlib import Path


def smoke(root):
    label = "com.github.darron.prw.smoke." + uuid.uuid4().hex
    target = f"gui/{os.getuid()}/{label}"
    binary = root / "prw & smoke"
    subprocess.run(["go", "build", "-ldflags", f"-X main.serviceLabel={label}",
                    "-o", binary, "./cmd/prw"], check=True)
    env = dict(os.environ, HOME=str(root), XDG_STATE_HOME=str(root / "state"),
               XDG_RUNTIME_DIR=str(root / "run"), PRW_GRAPHITE_DIR="",
               GH_TOKEN="fixture-only-never-serialize")
    agent = root / "Library/LaunchAgents" / (label + ".plist")

    def run(*args):
        return subprocess.check_output([binary, *args], env=env, text=True, timeout=45)

    def status():
        return json.loads(run("daemon", "status", "--json"))

    def job():
        return subprocess.run(["launchctl", "print", target], text=True, capture_output=True)

    assert job().returncode == 113
    try:
        assert not status()["installed"]
        print(run("daemon", "install"), flush=True)
        data = plistlib.loads(agent.read_bytes())
        assert data["Label"] == label and data["ProgramArguments"][0] == str(binary)
        assert data["KeepAlive"] and data["RunAtLoad"]
        assert b"fixture-only" not in agent.read_bytes()
        first = status()
        assert first["installed"] and first["running"] and first["manager"] == "launchd"
        assert json.loads(run("ps", "--json")) == []
        run("daemon", "install")
        run("daemon", "start")
        assert status()["pid"] == first["pid"]
        run("daemon", "restart")
        current = status()
        assert current["running"] and current["pid"] != first["pid"]
        print("Verified repeat install, start and restart", flush=True)
        # Signal only the disposable job whose PID matches the socket.
        pid = current["pid"]
        assert pid > 1 and re.search(rf"\bpid = {pid}\b", job().stdout)
        os.kill(pid, signal.SIGKILL)
        deadline = time.monotonic() + 20
        while time.monotonic() < deadline:
            state = status()
            if state["running"] and state["pid"] != pid:
                break
            time.sleep(0.2)
        else:
            raise RuntimeError("launchd did not recover after the simulated crash")
        print("Verified automatic crash recovery", flush=True)
        run("daemon", "stop")
        run("daemon", "stop")
        assert not status()["running"] and status()["installed"]
        run("daemon", "start")
        assert status()["running"]
        moved = root / "upgraded-prw"
        moved.symlink_to(binary)
        binary = moved
        run("daemon", "install")
        assert plistlib.loads(agent.read_bytes())["ProgramArguments"][0] == str(moved)
        assert status()["running"]
        assert "listening on" in run("daemon", "logs", "-n", "2")
        assert Path(first["log"]).stat().st_mode & 0o777 == 0o600
        assert "fixture-only" not in run("daemon", "logs")
        run("daemon", "uninstall")
        run("daemon", "uninstall")
        assert not status()["installed"] and not status()["running"]
        assert not agent.exists() and job().returncode == 113
        print("Verified stop, start, upgrade, private logs and removal", flush=True)
    finally:
        if job().returncode == 0:
            subprocess.run(["launchctl", "bootout", target], check=True)


if __name__ == "__main__":
    if sys.platform != "darwin":
        sys.exit("Requires a logged-in macOS GUI user")
    with tempfile.TemporaryDirectory(prefix="prw-", dir="/private/tmp") as tmp:
        smoke(Path(tmp))
