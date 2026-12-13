#!/usr/bin/env python3
"""Install the PaperMCDash console on the Linux Docker host.

Run with sudo python3 -I setup-console.py to preview, then add --apply.
No external Python packages required. Never sends commands to Paper.
"""
import argparse
import grp
import hashlib
import json
import os
import platform
from pathlib import Path
import pwd
import re
import shutil
import socket
import subprocess
import sys
import tempfile
from textwrap import indent
import time
import urllib.request


VERSION = "v0.2.0-beta.3"
SOURCE = f"https://github.com/Crosis47/PaperMCDash.git#{VERSION}"
BRIDGE_RELEASES = {
    "x86_64": ("amd64", "b897dfd69e70c778c1d0122ee9cfddb1ab18a9f081aa8cc50770eb5a458bfdbc"),
    "aarch64": ("arm64", "7517e3d69cdceed2ba9030b3d4f2c756e12a38dba433a3b3f4ade3a4e26d82a1"),
}
IMAGE = "ghcr.io/crosis47/papermcdash:"
BRIDGE = Path("/usr/local/bin/paper-terminal")
SERVICE = Path("/etc/systemd/system/paper-terminal.service")
SOCKET = Path("/run/paper-terminal/console.sock")
CONTROL = Path(str(SOCKET) + ".control")
CONTAINER_SOCKET = "/paper-terminal/console.sock"
COMPOSE = ("docker", "compose")
MARKER = "# Managed by PaperMCDash setup-console.py\n"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def output(*cmd):
    return subprocess.check_output(cmd, text=True).strip()


def run(*cmd):
    subprocess.run(cmd, check=True)


def bridge_binary():
    arch, expected = BRIDGE_RELEASES[platform.machine()]
    url = (f"https://github.com/Crosis47/PaperMCDash/releases/download/{VERSION}/"
           f"papermcdash-terminal-{VERSION}-linux-{arch}")
    with urllib.request.urlopen(url, timeout=60) as response:
        data = response.read()
    require(hashlib.sha256(data).hexdigest() == expected, "Bridge checksum mismatch.")
    return data


def unit(user, group, target, launcher=None):
    setting = f"Environment=PAPER_START_SCRIPT={launcher}\n" if launcher else ""
    return MARKER + f"""[Unit]
Description=PaperMCDash tmux console bridge

[Service]
User={user}
Group={group}
RuntimeDirectory=paper-terminal
RuntimeDirectoryMode=0750
RuntimeDirectoryPreserve=yes
UMask=0007
{setting}ExecStart={BRIDGE} -target ={target} -socket {SOCKET}
KillMode=process
ExecStopPost=/usr/bin/rm -f {SOCKET} {CONTROL}
Restart=on-failure
RestartSec=3
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
"""


def overlay(gid):
    return MARKER + f"""services:
  dashboard:
    group_add:
      - "{gid}"
    environment:
      PPU_TERMINAL_SOCKET: {CONTAINER_SOCKET}
    volumes:
      - type: bind
        source: {SOCKET.parent}
        target: /paper-terminal
        read_only: true
        bind:
          create_host_path: false
"""


def config(*flags):
    services = json.loads(output(*COMPOSE, *flags, "config", "--format", "json"))["services"]
    require("dashboard" in services, "Compose has no dashboard service.")
    return services["dashboard"]


def check_config(service, gid):
    env = service.get("environment", {})
    image = service.get("image", "")
    require((image.startswith(IMAGE) and not service.get("build")) or
            (not image and service.get("build", {}).get("context") == SOURCE),
            f"Expected a tagged {IMAGE} image or the original {SOURCE} build context.")
    if env.get("PPU_OIDC_ISSUER"):
        require(env.get("PPU_OIDC_ADMIN_SUBJECTS") or env.get("PPU_OIDC_ADMIN_GROUPS"),
                "Configure at least one dashboard OIDC admin first.")
    else:
        require(env.get("PPU_PASSWORD"), "Configure dashboard OIDC or PPU_PASSWORD first.")
    require(env.get("PPU_TERMINAL_SOCKET") == CONTAINER_SOCKET
            and str(gid) in map(str, service.get("group_add", []))
            and any(v.get("source") == str(SOCKET.parent) and v.get("read_only")
                    and v.get("target") == "/paper-terminal" for v in service.get("volumes", [])),
            "Compose did not load the expected socket, read-only mount and group.")


def pane(user, target):
    fmt = "#{pane_pid} #{pane_dead} #{synchronize-panes} #{destroy-unattached} #{exit-unattached} #{pane_in_mode}"
    probe = subprocess.run(["runuser", "-u", user, "--", "tmux", "display-message",
                            "-p", "-t", "=" + target, fmt], capture_output=True, text=True)
    if probe.returncode:
        require("no server running" in probe.stderr or "No such file or directory" in probe.stderr,
                probe.stderr.strip())
        return None
    details = probe.stdout.split()
    if not details or details == ["0", "off", "0"] or details[1:2] == ["1"]:
        return None
    require(details and details[0].isdigit(), f"Start the Paper pane {target} as {user} first.")
    require(details[1:] == ["0", "0", "off", "0", "0"],
            f"tmux returned {details[1:]}. The bridge needs '0 0 off 0 0'. "
            "Check copy mode, synchronize-panes, destroy-unattached, exit-unattached and tmux version.")
    proc = Path("/proc") / details[0]
    print(f"Pane {target}, PID {proc.name}, process {Path(os.readlink(proc / 'exe')).name}")
    return proc


def find_script(proc):
    argv = (proc / "cmdline").read_bytes().rstrip(b"\0").decode().split("\0")
    if len(argv) < 2 or Path(argv[0]).name not in ("bash", "sh", "dash"):
        return None
    if argv[1].startswith("-"):
        return None
    path = Path(argv[1])
    if not path.is_absolute():
        # A script can change directory. Prefer the interpreter's open file.
        for fd in ("255", "10"):
            handle = proc / "fd" / fd
            if handle.is_file() and handle.resolve().name == path.name:
                return handle.resolve()
        path = (proc / "cwd").resolve() / path
    return path if path.is_file() else None


def startup_change(text):
    """Only change a single final foreground Java launch in a simple shell script."""
    lines = text.splitlines(keepends=True)
    commands = []
    for i, line in enumerate(lines):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if commands and commands[-1][1].endswith("\\"):
            start, previous = commands.pop()
            commands.append((start, previous[:-1] + " " + line.strip()))
        else:
            commands.append((i, line.strip()))
    if not commands:
        return None
    index, launch = commands[-1]
    if not re.match(r'(?:exec\s+)?(?:(?:/[\w.+/-]+/)?java|"\$\{?JAVA_HOME\}?/bin/java")\s+', launch):
        return None
    if re.search(r'[;&|`<>]|\$\(|\\$', launch):
        return None
    for _, command in commands[:-1]:
        if not re.match(r"^(?:cd\s|set\s|export\s|[A-Za-z_]\w*=|echo\s|umask\s)", command):
            return None
        if command.startswith("cd "):
            command = re.sub(r"\s*\|\|\s*exit(?:\s+1)?$", "", command)
        if re.search(r'[;`|<>&]|\$\(', command):
            return None
    if launch.startswith("exec "):
        return text
    lines[index] = re.sub(r"^(\s*)", r"\1exec ", lines[index], count=1)
    return "".join(lines)


# These two launchers send a command to a shell in tmux. Neither launcher
# remains in /proc after startup, so inspect their files as a pair.
LAUNCH_TAILS = {
    "start": ("    # Create tmux session if necessary.",
              "8491021076c7434bb190f67c6cf78c4fe15135556ea32b0e16aa2bf5e0c48eb8"),
    "restart": ("# Allow the Minecraft server to finish shutting down",
                "5bf332716efe26fdafda6d9c004c0985aadf51f3336ab9ad81a4fe0a27d9c2ed"),
}
LAUNCH_MARKER = "# PaperMCDash native tmux console"
TMUX_LAUNCH = r'''# A new pane must run Java directly. Keep the existing session on the
# first upgrade if it still has the old idle shell waiting for a command.
target="=$TMUX_SESSION:0.0"
if ! tmux has-session -t "=$TMUX_SESSION" 2>/dev/null; then
    tmux new-session -d -s "$TMUX_SESSION" -c "$SERVER_DIR" \
        java "${JAVA_ARGS[@]}" -jar paper.jar --nogui || exit 1
elif [[ $(tmux display-message -p -t "$target" '#{pane_dead}') == 1 ]]; then
    tmux respawn-pane -t "$target" -c "$SERVER_DIR" \
        java "${JAVA_ARGS[@]}" -jar paper.jar --nogui || exit 1
else
    case "$(tmux display-message -p -t "$target" '#{pane_current_command}')" in
        bash|sh|dash|zsh)
            printf -v command 'cd %q && exec ' "$SERVER_DIR"
            printf -v args '%q ' java "${JAVA_ARGS[@]}" -jar paper.jar --nogui
            tmux send-keys -t "$target" -l "$command$args" || exit 1
            tmux send-keys -t "$target" Enter || exit 1
            ;;
        *)
            echo "Cannot start Paper: $target is busy or unavailable." >&2
            exit 1
            ;;
    esac
fi
'''
RESTART_WAIT = r'''# The Java pane can disappear during shutdown. Wait outside its tty.
if [[ "${1:-}" != --wait-for-paper ]]; then
    setsid -f /bin/bash "$0" --wait-for-paper </dev/null \
        >>"$SERVER_DIR/paper-restart.log" 2>&1
    exit $?
fi
unset TMUX TMUX_PANE
sleep 3
for ((attempt=0; attempt<120; attempt++)); do
    if ! pgrep -u "$(id -u)" -f '[j]ava[[:space:]].*-jar[[:space:]]paper\.jar([[:space:]]|$)' >/dev/null; then
        # Allow tmux to finish removing the old pane or return to its shell.
        sleep 1
        break
    fi
    sleep 1
done
if ((attempt == 120)); then
    echo "Paper is still running after two minutes. Restart cancelled." >&2
    exit 1
fi

'''


def tmux_change(role, text):
    marker, expected = LAUNCH_TAILS[role]
    text = text.replace("\r\n", "\n")
    # The bridge executes the launcher directly. Linux requires #! at byte zero.
    if text.lstrip("\n").startswith("#!/bin/bash\n"):
        text = text.lstrip("\n")
    if role == "start":
        body = ('echo "Starting Minecraft server."\n' + TMUX_LAUNCH +
                'echo "To access the console: tmux attach -t $TMUX_SESSION"\n'
                'echo "To detach: Ctrl+B, then D"\n')
        tail = indent(LAUNCH_MARKER + "\n" + body, "    ") + "fi\n"
    else:
        tail = LAUNCH_MARKER + "\n" + RESTART_WAIT + TMUX_LAUNCH
    if text.endswith(tail):
        return text
    prefix, match, old = text.partition(marker)
    require(match and hashlib.sha256((match + old).rstrip().encode()).hexdigest() == expected
            and 'TMUX_SESSION="minecraft"' in prefix and 'SERVER_DIR="/home/minecraft/server"' in prefix
            and "JAVA_ARGS=(" in prefix, f"Unrecognized {role}.sh launch block. No automatic edit.")
    return prefix + tail


def plan_pair(args, home, uid):
    roots = (home, home / "server")
    paths = {}
    for role, explicit in (("start", args.startup), ("restart", args.restart)):
        choices = [explicit] if explicit else [root / (role + ".sh") for root in roots]
        paths[role] = [p for p in choices if p.is_file()]
    if not args.restart and not any(
            p.stat().st_size < 1024 * 1024 and b"TMUX_SESSION=" in p.read_bytes()
            and (b"JAVA_COMMAND" in p.read_bytes() or LAUNCH_MARKER.encode() in p.read_bytes())
            for p in paths["start"] + paths["restart"]):
        return None
    require(args.target == "minecraft:0.0", "The supplied scripts use minecraft:0.0.")
    require(shutil.which("setsid") and shutil.which("pgrep"), "Install setsid and pgrep first.")
    changes = []
    for role, choices in paths.items():
        require(len(choices) == 1, "Specify both paths using --startup /path/start.sh --restart /path/restart.sh.")
        path = choices[0]
        st = path.stat()
        require(path.is_absolute() and not path.is_symlink() and st.st_uid == uid and
                st.st_nlink == 1 and st.st_size < 1024 * 1024, f"Check owner and path of {path}.")
        original = path.read_bytes()
        data = tmux_change(role, original.decode()).encode()
        subprocess.run(["/bin/bash", "-n"], input=data, check=True, env={"PATH": "/usr/bin:/bin"})
        if original != data:
            print(f"Will update the tmux launch block in {path}.")
            changes.append((path, original, data))
        else:
            print(f"Already configured: {path}")
    return changes


def plan_startup(args, proc, uid):
    if Path(os.readlink(proc / "exe")).name == "java":
        print("Java already owns the pane. No Paper restart needed.")
        return None
    if args.skip_startup:
        print("Leaving the launcher alone. The console will need a direct Java pane.")
        return None
    path = args.startup or find_script(proc)
    require(path and path.is_absolute() and path.is_file() and not path.is_symlink(),
            "Could not identify a regular startup script. Pass --startup /absolute/path/start.sh "
            "or --skip-startup to install only the bridge and dashboard settings.")
    print(f"Startup script: {path}")
    st = path.stat()
    require(st.st_uid == uid and st.st_nlink == 1 and st.st_size < 1024 * 1024,
            "Unexpected launcher ownership, links or size. Inspect it manually or use --skip-startup.")
    original = path.read_bytes()
    updated = startup_change(original.decode())
    require(updated is not None, "Cannot safely add exec to this launcher. It may restart Paper or run "
            "other commands. Use --skip-startup to leave it alone and install the other components.")
    if updated.encode() == original:
        print("Launcher already uses exec. Check that its parent also uses exec.")
        return None
    print("Will prefix the final Java command with exec, keeping its arguments.")
    return path, original, updated.encode()


def write_file(path, data, mode, backup):
    require(not path.is_symlink(), f"Refusing to replace symlink {path}")
    old = path.stat() if path.exists() else None
    if old:
        if path.read_bytes() == data and old.st_mode & 0o777 == mode:
            return
        run("cp", "-a", "--parents", str(path), str(backup))
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        name = Path(tmp.name)
        try:
            tmp.write(data)
            tmp.flush()
            if old:
                os.fchown(tmp.fileno(), old.st_uid, old.st_gid)
            os.fchmod(tmp.fileno(), mode)
            os.replace(name, path)
        finally:
            name.unlink(missing_ok=True)


def verify(uid, gid, direct, expect_start=False):
    run("systemctl", "is-active", "--quiet", "paper-terminal.service")
    require(SOCKET.is_socket() and SOCKET.stat().st_uid == uid and SOCKET.stat().st_gid == gid,
            f"Check ownership of {SOCKET} and journalctl -u paper-terminal.")
    inside = (*COMPOSE, "exec", "-T", "dashboard")
    # Inspect the process actually serving the page. The Compose tag can be
    # newer than the running image, and BusyBox grep can miss embedded HTML.
    binary = subprocess.check_output((*inside, "cat", "/proc/1/exe"))
    require(b'id="server-banner"' in binary and b"PPU_TERMINAL_SOCKET" in binary,
            "Update the dashboard to v0.2.0-beta.3 or newer for server controls.")
    run(*inside, "sh", "-c", 'test -S "$PPU_TERMINAL_SOCKET" && test -S "$PPU_TERMINAL_SOCKET.control" && test -w "$PPU_TERMINAL_SOCKET.control"')
    require(str(gid) in output(*inside, "id", "-G").split()
            and output(*inside, "printenv", "PPU_TERMINAL_SOCKET") == CONTAINER_SOCKET,
            "The running dashboard has the wrong group or socket setting.")
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(6)
        client.connect(str(CONTROL))
        client.sendall(b'{"action":"status"}\n')
        status = json.loads(client.makefile("rb").readline(4096))
    print("Control bridge active. Paper:", status["state"])
    if status["state"] == "stopped":
        if expect_start:
            require(status["canStart"], "The bridge did not load PAPER_START_SCRIPT.")
        print("Start enabled." if status["canStart"] else "Set --launcher to enable Start.")
        return
    if not direct:
        print("PENDING: Java must own the tmux pane. Restart Paper with the updated launcher "
              "at your next scheduled restart. Then rerun with --check.")
        return
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(6)
        client.connect(str(SOCKET))
        header = client.makefile("rb").readline(64)
        require(re.fullmatch(rb"\d+ \d+\n", header),
                "Bridge could not attach to Paper. Check journalctl -u paper-terminal -n 30.")
    print("Bridge received the terminal dimensions. Sign in as admin and open Console.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    action = parser.add_mutually_exclusive_group()
    action.add_argument("--apply", action="store_true", help="install and recreate only the dashboard")
    action.add_argument("--check", action="store_true", help="check an existing installation")
    parser.add_argument("--directory", type=Path, default=Path("/opt/docker/PaperMCDash"))
    parser.add_argument("--user", default="minecraft", help="tmux owner")
    parser.add_argument("--target", default="minecraft:0.0", help="tmux session:window.pane")
    parser.add_argument("--bridge-only", action="store_true", help="upgrade the managed host bridge without changing Compose or Paper scripts")
    parser.add_argument("--launcher", type=Path, help="absolute path to the executable that starts detached tmux")
    launch = parser.add_mutually_exclusive_group()
    launch.add_argument("--startup", type=Path, help="absolute path to the Paper startup script")
    parser.add_argument("--restart", type=Path, help="absolute path to the matching tmux restart script")
    launch.add_argument("--skip-startup", action="store_true", help="do not edit the Paper launcher")
    args = parser.parse_args()
    require(not (args.skip_startup and args.restart), "--skip-startup cannot be used with --restart.")
    require(os.geteuid() == 0, "Run with sudo python3 -I setup-console.py")
    require(re.fullmatch(r"[a-z_][a-z0-9_-]*", args.user)
            and re.fullmatch(r"[\w-]+:\d+\.\d+", args.target), "Invalid user or pane name.")
    account = pwd.getpwnam(args.user)
    uid, gid = account.pw_uid, account.pw_gid
    group = grp.getgrgid(gid).gr_name
    require(uid and gid and re.fullmatch(r"[a-z_][a-z0-9_-]*", group),
            "Use a non-root tmux account with a private primary group.")
    os.chdir(args.directory)
    base = next((p for p in map(Path, ("compose.yaml", "compose.yml", "docker-compose.yaml",
                                       "docker-compose.yml")) if p.is_file()), None)
    require(base, f"No Compose file found in {Path.cwd()}.")
    override = base.with_name(base.stem + ".override.yaml").absolute()
    proc = None if args.bridge_only else pane(args.user, args.target)
    if args.check:
        check_config(config(), gid)
        direct = proc is None or Path(os.readlink(proc / "exe")).name == "java"
        verify(uid, gid, direct)
        if not direct:
            sys.exit(2)
        return
    print("APPLY" if args.apply else "PREVIEW (no installation changes)")
    print(f"Compose: {base.absolute()}  |  Bridge account: {args.user}:{group} (GID {gid})")
    print(f"Members of {group} will have console access through the socket.")
    for path in [SERVICE, override, override.with_suffix(".yml")]:
        require(not path.is_symlink() and (not path.exists() or
                (path != override.with_suffix(".yml") and path.read_text().startswith(MARKER))),
                f"Existing custom file {path} would conflict. Leaving it intact.")
    require(not BRIDGE.exists() or SERVICE.exists(), f"Unmanaged bridge at {BRIDGE}.")
    if args.bridge_only:
        require(SERVICE.is_file() and f"User={args.user}\n" in SERVICE.read_text()
                and f"-target ={args.target} " in SERVICE.read_text(),
                "Use the existing managed service's --user and --target.")
        check_config(config(), gid)
    changes = [] if args.bridge_only else None
    if not args.bridge_only and not args.skip_startup:
        changes = plan_pair(args, Path(account.pw_dir), uid)
    if changes is None:
        change = plan_startup(args, proc, uid) if proc else None
        changes = [change] if change else []
    launcher = args.launcher
    if not launcher and SERVICE.exists():
        previous = re.search(r"^Environment=PAPER_START_SCRIPT=(.+)$", SERVICE.read_text(), re.M)
        if previous:
            launcher = Path(previous[1])
    if not launcher and args.target == "minecraft:0.0":
        home = Path(account.pw_dir)
        planned = {path: data for path, _, data in changes}
        candidates = [p for p in (home / "start.sh", home / "server/start.sh")
                      if p.is_file() and p.stat().st_size < 1024 * 1024
                      and LAUNCH_MARKER.encode() in (planned.get(p) or p.read_bytes())]
        if len(candidates) == 1:
            launcher = candidates[0]
    if launcher:
        require(launcher.is_absolute() and re.fullmatch(r"/[\w./-]+", str(launcher))
                and launcher.is_file(), "Specify an absolute --launcher path without spaces.")
        run("runuser", "-u", args.user, "--", "test", "-x", str(launcher))
        print(f"Start button launcher: {launcher}")
    elif args.bridge_only:
        sys.exit("Specify --launcher /absolute/path/to/start.sh for your detached tmux launcher.")
    with tempfile.TemporaryDirectory(prefix="papermcdash-") as tmp:
        stage = Path(tmp)
        candidate = stage / "override.yaml"
        candidate.write_text(overlay(gid))
        service = config() if args.bridge_only else config("-f", str(base), "-f", str(candidate))
        check_config(service, gid)
        print("Docker server:", output("docker", "info", "--format", "{{.ServerVersion}}"))
        print(f"Will install {VERSION} at {BRIDGE} and update {SERVICE}.")
        image = service.get("image")
        if not args.bridge_only:
            print(f"Will update {override} and pull {image}." if image else f"Will rebuild the {VERSION} dashboard.")
        print("Paper will not be restarted.")
        if not args.apply:
            print("Review the paths, then repeat with --apply.")
            return
        binary = bridge_binary()
        if not args.bridge_only:
            if image:
                run(*COMPOSE, "pull", "dashboard")
            else:
                run(*COMPOSE, "build", "--no-cache", "dashboard")
        backup = Path("/var/backups/papermcdash-terminal")
        backup.mkdir(mode=0o700, parents=True, exist_ok=True)
        backup = Path(tempfile.mkdtemp(prefix=time.strftime("%Y%m%d-%H%M%S-"), dir=backup))
        print(f"Backups of replaced files: {backup}")
        write_file(BRIDGE, binary, 0o755, backup)
        write_file(SERVICE, unit(args.user, group, args.target, launcher).encode(), 0o644, backup)
        run("systemctl", "daemon-reload")
        run("systemctl", "enable", "paper-terminal.service")
        run("systemctl", "restart", "paper-terminal.service")
        for _ in range(50):
            if SOCKET.is_socket() and CONTROL.is_socket():
                break
            time.sleep(0.1)
        require(SOCKET.is_socket() and CONTROL.is_socket(), "Missing socket. Check journalctl -u paper-terminal -n 30.")
        if args.bridge_only:
            verify(uid, gid, True, expect_start=True)
            return
        write_file(override, candidate.read_bytes(), 0o644, backup)
        check_config(config(), gid)
        run(*COMPOSE, "up", "-d", "--no-deps", "--no-build", "--force-recreate", "dashboard")
        verify(uid, gid, proc is None or Path(os.readlink(proc / "exe")).name == "java", bool(launcher))
        for path, original, _ in changes:
            require(path.read_bytes() == original and not path.is_symlink(),
                    f"{path} changed during installation. Rerun preview.")
        installed = []
        try:
            for path, original, data in changes:
                write_file(path, data, path.stat().st_mode & 0o777, backup)
                installed.append((path, original))
                print(f"Updated {path}. The running Paper process was left alone.")
        except OSError:
            for path, original in installed:
                run("cp", "-a", str(backup / path.relative_to("/")), str(path))
            raise


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, ValueError, KeyError, subprocess.CalledProcessError) as exc:
        sys.exit(f"Setup stopped: {exc}")
