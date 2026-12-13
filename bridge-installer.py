#!/usr/bin/python3 -I
"""One-time Linux host setup for the PaperMCDash bridge install button."""
import argparse
import fcntl
import grp
import hashlib
import json
import os
from pathlib import Path
import platform
import pwd
import re
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

UNITS = Path("/etc/systemd/system")
HELPER = Path("/usr/local/libexec/papermcdash-bridge.py")
BRIDGE = Path("/usr/local/bin/paper-terminal")
SOCKET = Path("/run/paper-terminal/console.sock")
SERVICE = "paper-terminal.service"
INSTALLER = "papermcdash-bridge"
RELEASE = "https://github.com/Crosis47/PaperMCDash/releases/download"


def systemctl(*args):
    return subprocess.check_output(["systemctl", *args], text=True, timeout=40).strip()


def replace(path, data, mode):
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        try:
            tmp.write(data)
            tmp.flush()
            os.fchmod(tmp.fileno(), mode)
            os.replace(tmp.name, path)
        finally:
            Path(tmp.name).unlink(missing_ok=True)


def setup(args):
    existing = systemctl("show", SERVICE, "-p", "FragmentPath", "--value")
    if existing:
        command = systemctl("show", SERVICE, "-p", "ExecStart", "--value")
        if f"path={BRIDGE} " not in command or f"-socket {SOCKET} " not in command:
            raise ValueError("Expected the standard paper-terminal binary and console.sock path.")
        user = systemctl("show", SERVICE, "-p", "User", "--value")
        group = systemctl("show", SERVICE, "-p", "Group", "--value")
    else:
        user, group = args.user, ""
    account = pwd.getpwnam(user)
    group = group or grp.getgrgid(account.pw_gid).gr_name
    if not account.pw_uid or not grp.getgrnam(group).gr_gid:
        raise ValueError("Use a dedicated non-root tmux account and group.")
    if not re.fullmatch(r"[\w-]+:\d+\.\d+", args.target):
        raise ValueError("Use session:window.pane as the target.")
    settings = "[Service]\nKillMode=process\n"
    if args.launcher:
        if not re.fullmatch(r"/[\w./-]+", args.launcher):
            raise ValueError("Use an absolute launcher path without spaces.")
        subprocess.run(["runuser", "-u", user, "--", "test", "-x", args.launcher], check=True)
        settings += f"Environment=PAPER_START_SCRIPT={args.launcher}\n"
    elif existing:
        prior = UNITS / f"{SERVICE}.d/papermcdash-installer.conf"
        if prior.exists():
            settings = prior.read_text()
    if not existing:
        replace(UNITS / SERVICE, f"""[Service]
User={user}
Group={group}
RuntimeDirectory=paper-terminal
RuntimeDirectoryMode=0750
RuntimeDirectoryPreserve=yes
UMask=0007
ExecStart={BRIDGE} -target ={args.target} -socket {SOCKET}
ExecStopPost=/usr/bin/rm -f {SOCKET} {SOCKET}.control
Restart=on-failure
RestartSec=3
NoNewPrivileges=true
[Install]
WantedBy=multi-user.target
""".encode(), 0o644)
    replace(UNITS / f"{SERVICE}.d/papermcdash-installer.conf", settings.encode(), 0o644)
    replace(HELPER, Path(__file__).read_bytes(), 0o755)
    replace(UNITS / f"{INSTALLER}.socket", f"""[Socket]
ListenStream={SOCKET}.install
Accept=yes
SocketGroup={group}
SocketMode=0660
DirectoryMode=0755
MaxConnections=4
RemoveOnStop=yes
[Install]
WantedBy=sockets.target
""".encode(), 0o644)
    replace(UNITS / f"{INSTALLER}@.service", f"""[Service]
ExecStart=/usr/bin/python3 -I {HELPER} --serve
StandardInput=socket
StandardOutput=socket
StandardError=journal
RuntimeMaxSec=150
""".encode(), 0o644)
    systemctl("daemon-reload")
    systemctl("enable", INSTALLER + ".socket")
    systemctl("restart", INSTALLER + ".socket")
    print(f"Installer ready. Share {SOCKET.parent} with the dashboard, GID {grp.getgrnam(group).gr_gid}.")
    print("Open Console and select Install or Update bridge.")
    if not args.launcher:
        print("Start requires PAPER_START_SCRIPT on the host service.")


def version_key(tag):
    match = re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)(?:-(alpha|beta|rc)(?:\.(\d+))?)?", tag)
    if not match:
        raise ValueError("Invalid release version.")
    major, minor, patch, stage, serial = match.groups()
    return int(major), int(minor), int(patch), ("alpha", "beta", "rc", None).index(stage), int(serial or 0)


def download(url, limit):
    with urllib.request.urlopen(url, timeout=25) as response:
        data = response.read(limit + 1)
    if len(data) > limit:
        raise ValueError("Unexpected release asset size.")
    return data


def install(tag):
    version = version_key(tag)
    marker = HELPER.with_suffix(".version")
    if version < version_key("v0.2.0-beta.3") or (marker.exists() and version < version_key(marker.read_text().strip())):
        raise ValueError("Refusing an older bridge release.")
    arch = {"x86_64": "amd64", "aarch64": "arm64"}[platform.machine()]
    name = f"papermcdash-terminal-{tag}-linux-{arch}"
    base = f"{RELEASE}/{tag}/"
    checksums = download(base + "SHA256SUMS", 65536).decode().splitlines()
    expected, = [line.split()[0] for line in checksums if line.split()[1:] == [name]]
    data = download(base + name, 32 << 20)
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError("Bridge checksum mismatch.")
    previous = BRIDGE.read_bytes() if BRIDGE.exists() else None
    systemctl("stop", SERVICE)
    try:
        replace(BRIDGE, data, 0o755)
        systemctl("enable", "--now", SERVICE)
        for _ in range(40):
            try:
                with socket.socket(socket.AF_UNIX) as client:
                    client.settimeout(4)
                    client.connect(str(SOCKET) + ".control")
                    client.sendall(b'{"action":"status"}\n')
                    if json.loads(client.makefile("rb").readline(4096)).get("state"):
                        replace(marker, tag.encode(), 0o644)
                        return
            except OSError:
                pass
            time.sleep(0.25)
        raise RuntimeError("The updated bridge did not respond.")
    except Exception:
        systemctl("stop", SERVICE)
        if previous is not None:
            replace(BRIDGE, previous, 0o755)
            systemctl("start", SERVICE)
        else:
            BRIDGE.unlink(missing_ok=True)
        raise


def serve():
    try:
        with socket.fromfd(0, socket.AF_UNIX, socket.SOCK_STREAM) as conn:
            conn.settimeout(5)
            tag = conn.makefile("rb").readline(80).decode("ascii").strip()
        with HELPER.open("rb") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            install(tag)
        print("ok")
    except Exception as exc:
        print(str(exc), file=sys.stderr)
        print("failed")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--user", default="minecraft")
    parser.add_argument("--target", default="minecraft:0.0")
    parser.add_argument("--launcher", help="Executable that creates the detached tmux session")
    parser.add_argument("--serve", action="store_true", help=argparse.SUPPRESS)
    options = parser.parse_args()
    if os.geteuid() != 0:
        sys.exit("Run the setup once with sudo python3 -I bridge-installer.py")
    if options.serve:
        serve()
    else:
        setup(options)
