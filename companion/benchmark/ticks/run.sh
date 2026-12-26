#!/bin/bash
set -eu
root=$(realpath "$1")
shift
cd "$(dirname "$0")"
mkdir -p "$root/classes/lab"
cp=$(find "$root/base/libraries" -name "*.jar" | paste -sd:)
javac -proc:none -cp "$cp" -d "$root/classes" IncidentLab.java
printf "name: IncidentLab\nmain: lab.IncidentLab\nversion: 1.0\napi-version: '1.21.11'\ndepend: [PaperMCDash]\n" > "$root/classes/plugin.yml"
jar cf "$root/base/plugins/IncidentLab.jar" -C "$root/classes" .
cat > "$root/base/server.properties" <<EOF
server-ip=127.0.0.1
server-port=25596
online-mode=false
view-distance=2
simulation-distance=2
pause-when-empty-seconds=-1
level-type=minecraft:flat
level-seed=405
spawn-protection=0
enable-rcon=false
EOF
for run in "$@"; do
  mode=detailed; enabled=true; age=30
  case "$run" in off*) enabled=false;; h*) mode=hybrid; age=${run:1:2};; esac
  dest="$root/$run"
  mkdir "$dest"
  cp -a "$root/base/." "$dest/"
  (
    cd "$dest"
    mkdir snapshots
    mkfifo delay.pipe
    cat > plugins/PaperMCDash/config.yml <<EOF
config-version: 1
spike-profiler: $enabled
spike-sampling-mode: $mode
spike-escalation-ms: $age
auto-profile: false
plugin-sockets: false
live-url: ''
plan-history: false
player-traffic: true
exclude-lan-ping: true
EOF
    echo "Starting $run"
    timeout 120 java -Xms2G -Xmx2G -XX:+UseG1GC -XX:ActiveProcessorCount=6 -Xlog:safepoint,gc:file=vm.log:uptimemillis -jar paper.jar --nogui > console.log 2>&1 &
    pid=$!
    while kill -0 "$pid" 2>/dev/null; do
        f=plugins/PaperMCDash/spikes.json
        if [[ -s $f ]]; then cp "$f" "snapshots/$(stat -c %Y "$f").json" || true; fi
        sleep 0.25
    done
    wait "$pid"
    test -s ticks.csv
    cat stats
  )
done
