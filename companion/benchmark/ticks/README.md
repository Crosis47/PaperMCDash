# Paper tick sampler lab

This harness runs only on a disposable Linux server. It deliberately stalls ticks, runs full GCs, writes a local SQLite database, creates a FIFO, loads new chunks, changes blocks, spawns cows and shuts down its own server. Keep the benchmark plugin out of normal plugin directories. It expects an isolated loopback port 25596. It does not require a dashboard or an AI provider.

## Reproduce

Use a Java 26 JDK, Maven, Bash, Python 3, and Go 1.26 or newer. From the companion directory build the existing checkout, including its local hybrid changes.

~~~sh
mvn -Drevision=0.2.0-beta.49-tick-lab package
lab=$(mktemp -d)
mkdir -p "$lab/base/plugins/PaperMCDash"
cp target/*49-tick-lab.jar "$lab/base/plugins/"
~~~

Put Paper 26.3 build 278 at "$lab/base/paper.jar" and a copy of an already prepared flat test world at "$lab/base/world". Use a test server with the Minecraft EULA accepted, with its eula.txt and matching cache in base. Prepare libraries with Paperclip. The run script expects an empty test database and no other plugins.

~~~sh
(cd "$lab/base" && java -Dpaperclip.patchonly=true -jar paper.jar)
bash benchmark/ticks/run.sh "$lab" detail1 h301 off1 h151 h152 off2 h302 detail2
python benchmark/ticks/replay.py "$lab"
python benchmark/ticks/analyze.py "$lab"
~~~

Each name creates a fresh directory and copies the base. The h runs use two digits for the threshold in ms followed by a replicate number. Keep run names unique. Run sequentially. If moving results between Windows and Linux, copy stats, ticks.csv, snapshots/, vm.log and console.log from each run to the corresponding results subdirectory. Run replay from a checkout with the same Go code and tests. It uses a temporary Go overlay to invoke the real archive validator, automatic detector, evidence budget and prompt preparation without dispatching requests. It starts a five-second polling clock at the first archive timestamp. It also models the one-hour gate with a fresh budget. No saved dashboard settings are modified.

## Optional allocation experiment

Run cache.py once from this same checkout using Maven with dependencies cached. It builds a separate source copy under target/tick-lab/variant. In a second empty lab use the same base files but substitute the cache-lab JAR for the companion. Run the same script with names cache1 cache2. Bring those result directories alongside the other runs before replay and analysis. The variant is a benchmark experiment only.

## Outputs and interpretation

* summary.csv records per-run nearest-rank percentiles, strict threshold counts, CPU, heap allocation, collections and JVM safepoint statistics. The median averages the middle two observations. CPU percentages use one logical CPU as 100%. ThreadMXBean allocation is cumulative Java heap allocation. Sampler figures cover only the named sampler thread. Process figures include JFR, Spark, world processing and the harness. Collection times come from GC MXBeans. Safepoint totals include reaching and leaving the safepoint. They can overlap other costs.
* phases.csv breaks down tick durations by workload. ticks.csv in each run maps workload index to the companion sequence read at MONITOR priority, task label, Paper tick duration and expected owner thread IDs. Incident labels are known independently of captured stacks.
* diagnostics.csv scores 37 injected ticks per run. The archive stage is the union of snapshots, final is the last bounded archive, eligible applies the real per-tick evidence budget to each tick separately, trigger is the union of detector selections before cooldown, and admitted models the initial hourly allowance. The last two stages are simulations of local prompt preparation. Zero eligible incidents in an admitted prompt can mean an earlier workload spike won the selection.
* early15 and early30 count ticks with a retained main wall sample strictly before that many milliseconds. The sample timestamp is taken after collection. This cannot count attempts that returned no stack. wrongTick looks for any other injected method on the main wall path. Owner checks compare blocked wall IDs and corresponding worker IDs with the harness. ownerStart and ownerFinish check the two phases of one continuous lock hold. ownerA and ownerB are sequential waits on distinct monitors held by different workers. The latter tests changing blockers within one tick, not a JVM monitor handover at a precise instant.
* The profiler stores only slow ticks. Missing archive paths for ordinary sub-50 ms work are expected. JFR activity is checked through the saved events and GC overlaps. A snapshot may contain only 24 spikes and the original 3-second finalization delay is preserved. The harness allows 110 ticks for draining after the measured window.
