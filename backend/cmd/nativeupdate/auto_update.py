"""Update the root-owned managed-linux manager and its isolated runtime together."""

import hashlib
import hmac
import http.client
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

UNIT = "ccplant-managed-linux"
BASE = Path("/opt") / UNIT
CONFIG = Path("/etc") / UNIT
POOL = Path("/sys/fs/cgroup/system.slice") / (UNIT + "-helper.service/pool")
MANAGER = Path("manager/ccplant")
RUNTIME = Path("ccplant")


CONFIG_FILE = CONFIG / "config.json"
BINARIES = (RUNTIME, MANAGER)


def configure_instance(unit, base, config, credentials):
    global UNIT, BASE, CONFIG_FILE, CONFIG, POOL, MANAGER, BINARIES
    UNIT = unit
    BASE = Path(base)
    CONFIG_FILE = Path(config)
    CONFIG = Path(credentials).parent
    # Standard installs use one executable for the daemon and local runtime.
    MANAGER = RUNTIME
    BINARIES = (MANAGER,)
    POOL = None


def status():
    listen = json.loads(CONFIG_FILE.read_text())["listen"]
    host, port = listen.rsplit(":", 1)
    if host in ("", "0.0.0.0", "[::]", "localhost"):
        host = "127.0.0.1"
    if host == "[::1]":
        host = "::1"
    if host not in ("127.0.0.1", "::1"):
        raise ValueError("expected a loopback manager")
    key = json.loads((CONFIG / "credentials.json").read_text())["connection_token"]
    path = "/internal/esm-management/status"
    stamp = str(int(time.time()))
    message = f"GET\n{path}\n{stamp}\n".encode()
    signature = hmac.new(key.encode(), message, hashlib.sha256).hexdigest()
    client = http.client.HTTPConnection(host, int(port), timeout=3)
    try:
        client.request(
            "GET",
            path,
            headers={
                "X-Timestamp": stamp,
                "X-Hub-Signature-256": "sha256=" + signature,
            },
        )
        response = client.getresponse()
        if response.status != 200:
            raise RuntimeError(f"manager status HTTP {response.status}")
        result = json.loads(response.read(65536))
        if result["status"] != "online":
            raise RuntimeError("manager not online")
        return result
    finally:
        client.close()


def empty_pool():
    return (
        POOL is None
        or "populated 0" in (POOL / "cgroup.events").read_text().splitlines()
    )


def idle(version):
    current = status()
    return (
        current["version"] == version
        and current["active_sessions"] == 0
        and current["running_runners"] == 0
        and empty_pool()
    )


def cli(binary, action):
    return json.loads(
        subprocess.check_output([binary, "update", action, "--json"], timeout=135)
    )


def service(action):
    subprocess.run(["systemctl", action, UNIT], check=True, timeout=60)


def healthy(version):
    for _ in range(15):
        try:
            if status()["version"] == version:
                return True
        except (OSError, http.client.HTTPException, RuntimeError, ValueError):
            pass
        time.sleep(1)
    return False


def replace_pair(directory):
    # Hard links keep both backups available even if the second rename fails.
    for name in BINARIES:
        target = BASE / name
        link = directory / "next"
        link.unlink(missing_ok=True)
        os.link(directory / name, link)
        os.replace(link, target)


def install(stage, old, new):
    backup = BASE / "previous-release"
    with tempfile.TemporaryDirectory(dir=BASE) as tmp:
        saved = Path(tmp)
        (saved / "manager").mkdir()
        for name in BINARIES:
            os.link(BASE / name, saved / name)
        if not idle(old):
            print("Manager busy or changed, deferring update")
            return
        backup.mkdir(exist_ok=True, mode=0o700)
        (backup / "manager").mkdir(exist_ok=True)
        for name in BINARIES:
            os.replace(saved / name, backup / name)
        service("stop")
        try:
            if not empty_pool():
                print("Workload appeared during stop, deferring update")
                service("start")
                return
            replace_pair(stage)
            service("start")
            if not healthy(new):
                raise RuntimeError("updated manager failed health check")
        except Exception:
            if not empty_pool():
                raise RuntimeError("live workload prevents automatic rollback")
            service("stop")
            replace_pair(backup)
            service("start")
            if not healthy(old):
                raise RuntimeError("rollback failed health check")
            print("Restored", old)
            raise
        print("Updated", old, "to", new)


def main():
    check = cli(BASE / MANAGER, "check")
    old, new = check["current_version"], check["latest_version"]
    if old == new:
        print("Already current", old)
        return
    if not idle(old):
        print("Manager busy or changed, deferring", new)
        return
    with tempfile.TemporaryDirectory(dir=BASE) as tmp:
        stage = Path(tmp)
        (stage / "manager").mkdir()
        shutil.copy2(BASE / MANAGER, stage / MANAGER)
        # The release CLI verifies the signed manifest, digest and version
        # before replacing its own executable in this private staging area.
        result = cli(stage / MANAGER, "apply")
        if not result["updated"] or result["latest_version"] != new:
            raise RuntimeError("release changed during staging")
        if MANAGER != RUNTIME:
            shutil.copy2(stage / MANAGER, stage / RUNTIME)
        install(stage, old, new)


if __name__ == "__main__":
    if len(sys.argv) > 1:
        configure_instance(*sys.argv[1:])
    main()
