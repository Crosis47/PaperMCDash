# PaperMCDash continuous tick sampling review

**Keep detailed mode as the default when the spike profiler is enabled.** The hybrid modes consistently lost the later stack of a still-blocking worker. Knowing which worker owned a lock did not reveal what kept it locked. Lowering the escalation age did not restore that evidence.

## What was tested

All three supplied Spark profiles identify Paper 26.3 build 278 (3ea487e) and companion beta.48. The local HEAD is beta.49 (a4a8c8e). The hybrid implementation is in uncommitted changes. It includes the Java sampler, config parsing and reload, lock-info flag, archive ordering, Go evidence budgeting, dashboard display and tests. The recorded beta.48 version cannot be assumed to contain them. The working tree also contains bandwidth changes. The control and both mode comparisons used the same locally built companion including those changes. There was no deployment, provider call or production server access.

The supplied gc(1).log spans 5,455.553 seconds between first and last ThreadDump events. Across 233,427 such events the rate is 42.79/s, mean 0.0904 ms, maximum 12.794 ms and summed elapsed fraction 0.3867%. The supplied shorter-window rates and 93.85 MB per five minutes are separate production observations. The log alone does not identify the requester of each safepoint. The Spark files were used for metadata and sampler markers, without re-estimating their weighted allocation totals.

The current sampler runs at 10 ms fixed delay after an initial 5 ms delay and skips inactive ticks or ages below 3 ms. Detailed asks ThreadMXBean for 48 frames and lock metadata. Hybrid uses Thread.getStackTrace only while early and RUNNABLE, rechecks state and age, and falls back to detailed. The lightweight capture materializes the full stack before the 48-frame limit. Tick identity is rechecked after capture. Both use the same JFR stream and three-second archive delay. The profiler itself defaults off. Detailed remains the default mode when enabled.

## Method

Each row pools two independent 500-tick measurements following 120 warmup ticks per JVM. Order was detailed, hybrid 30, off, hybrid 15, then reversed. The extra cache experiment followed separately. Paper 26.3-278, Linux WSL2 Debian, OpenJDK 26.0.2.1+1-7, 2 GiB fixed heap, G1, six active processors, built-in Spark and the IncidentLab plugin were held constant. Runs used a copy of the same local flat world, two-chunk simulation and view distances, no players, offline loopback only and no dashboard connection. Each sampler mode used the same live history worker. The separate automatic eight-second profiler was disabled for all runs. Server JAR SHA-256 was 4f241ca112ac83c862ef6ccb06fa9b6f89a2e65a3ca20d0d3e0ab90815683a80.

Per run, 60 idle ticks preceded 80 simulated gameplay ticks (block changes, nearby queries and 5 ms of work), 70 entity ticks with up to 180 cows, 40 synchronous chunk loads, 80 ticks of eight 1 ms plugin tasks and 170 incident/recovery ticks. There were 25 spaced incidents and 12 consecutive alternating slow ticks. Tests included an actual FIFO read, SQLite writer contention, two successive blockers, a single owner changing methods, parking, forced full GCs, a deep stack and a 22 ms onset followed by different work. Exact IDs came from the worker threads and tick numbers from the companion metrics at tick end.

These short controlled runs measure a synthetic workload on a shared desktop, with concurrent development activity. Process CPU includes all threads. Initialization, forced collections and scheduler noise dominate some tails. Percentiles and especially maxima are descriptive. The lower hybrid p99 does not establish an improvement in gameplay latency. See the per-phase breakdown and per-run results before extrapolating. The production plugin set, player traffic, 353-thread load, exact JVM distribution and long-duration behavior were not reproduced.

## Results

Each mode covers 1,000 measured ticks over about 50 seconds total. Times are milliseconds. Percentiles pool all ticks including injected incidents. MB uses decimal units. CPU uses 100% per logical CPU.

| Mode | Median | p95 | p99 | Max | >50 | >100 | Process CPU | Sampler CPU | Sampler MB | All Java threads MB | GC count / ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Disabled | 5.48 | 108.29 | 167.31 | 261.27 | 81 | 54 | 44.29% | 0 | 0 | 1451.9 | 8 / 525 |
| Detailed | 5.68 | 108.60 | 202.45 | 291.96 | 83 | 54 | 54.34% | 1.21% | 5.526 | 1475.9 | 8 / 840 |
| Hybrid 30 | 5.71 | 108.42 | 167.35 | 353.39 | 84 | 54 | 53.59% | 1.01% | 5.357 | 1482.7 | 8 / 659 |
| Hybrid 15 | 5.60 | 108.43 | 167.34 | 298.92 | 83 | 54 | 50.66% | 0.93% | 5.262 | 1484.2 | 8 / 636 |
| Experimental detailed cache | 5.65 | 108.28 | 167.77 | 325.97 | 83 | 54 | 51.60% | 0.86% | 2.316 | 1496.5 | 8 / 669 |

| Mode | ThreadDump count | Per second | Mean ms | Max ms | Elapsed fraction |
|---|---:|---:|---:|---:|---:|
| Disabled | 0 | 0 | — | — | 0% |
| Detailed | 1252 | 24.96 | 0.1346 | 14.640 | 0.336% |
| Hybrid 30 | 833 | 16.59 | 0.1384 | 13.315 | 0.230% |
| Hybrid 15 | 916 | 18.28 | 0.1009 | 0.944 | 0.184% |
| Experimental detailed cache | 1289 | 25.70 | 0.1133 | 31.041 | 0.291% |

Hybrid 30 reduced frequency by 33.5%, sampler CPU time by 16.4% and sampler allocation by 3.1%. Hybrid 15 reduced frequency by 26.8% and allocation by 4.8%. Neither reduced the count above 100 ms. Detailed p99 was 209.87 and 167.44 across runs. Hybrid 30 sampler CPU was 251 and 255 ms versus 352 and 254 ms for detailed. Two runs cannot establish a reliable CPU or tail-latency improvement. The largest ThreadDump in the cache run spent 30.90 ms reaching the safepoint and 0.058 ms at it. Caching cannot eliminate that risk.

## Diagnostic ground truth

Each enabled mode had 74 injected incidents across its two runs. All 74 appeared in published snapshots with the correct plugin and incident method, including 24 consecutive-lag ticks alternating between two methods. No other injected method leaked into a main wall stack. All 74 had a wall sample before 30 ms. Detailed had one first sample at 23 ms (tick 540, forced GC), while every other enabled sample set had onset evidence before 15 ms. All four two-stage CPU incidents per mode retained both phases. All 18 expected owner IDs per mode were identified with corresponding owner stacks, including both workers on all six two-blocker ticks. JFR retained six GC overlaps and 30 expected file-read, park and monitor-enter events per mode. SQLite waits were identifiable in wall stacks. Disabled emitted no spike archive.

**The decisive loss was within a single blocking episode.** A worker held one monitor across ownerStart (45 ms) and ownerFinish (85 ms). Detailed and cached detailed captured both methods in 6/6 incidents each. Both hybrid thresholds captured ownerStart in 6/6 and ownerFinish in 0/6. SpikeRecorder.sample compares the blocked thread's owner ID, state, lock, blocked count and waited count. None changes when the owner changes methods. The cached Blocker therefore suppresses every later owner sample in that tick. JFR monitor events preserve identity and duration but do not recover the parked owner's second stack. A shorter escalation threshold cannot fix this. Repeated owner capture should be restored before reconsidering hybrid.

## Archive and automatic investigations

The snapshot union and final archive answer different questions. Only 22 of 37 injected incidents per run survived in each original mode's final 24-slot archive. In detailed, no injected monitor incident survived to the last snapshot. They were present earlier. This follows the recent-plus-largest retention policy.

The Go overlay replayed snapshots through spikeArchive, aiDetectors.detect and prepareInvestigation with sharing enabled. It checked the final prompt contains the saved evidence and separately checked timing-only mode omits paths. Per-tick serialization retained the correct main method, plugin, owner IDs and onset facts for all eligible injected ticks. The two-wall-path budget dropped 4 of 812 hybrid-30 hits and 4 of 804 hybrid-15 hits across those serialized traces. No dropped hybrid owner method could be reconstructed there.

The actual detector selects at most three longest recent ticks per prompt. At the simulated five-second polling phase it produced four candidate prompts per original enabled run. Only 1–3 distinct injected incidents per run appeared even before cooldown. With a fresh hourly allowance, the first prompt in each original enabled run contained the cold block update at tick 180, correctly labeled IncidentLab. No later injected incident could trigger another request in that hour. The archive is therefore a much richer record than a single investigation. Provider transport, model conclusions, persistence of a real budget and production timing were not tested. The one-hour limit was modeled locally.

## Lower-allocation alternative

The disposable cache.py experiment sizes frame lists to the captured depth and uses a sampler-only, 1,024-slot table for normalized frame labels and plugin lookup. Hits verify class, method and loader name. Collisions recompute the original result. It retains strings rather than class-loader objects, leaves JFR untouched and still performs every detailed stack and owner request. Sampler allocation fell 58.1% across the two runs, with 1.217 and 1.099 MB versus 2.804 and 2.722 MB. Total process allocation did not fall. This is the more promising allocation change for a separate review. Test long-lived cache occupancy, many plugins, ambiguous loaders and repeated reloads before shipping. No production code, sampling defaults or AI behavior changed.

See [reproduction instructions](README.md), [pooled measurements](pooled.csv), [individual runs](summary.csv), [workload phases](phases.csv) and [evidence scoring](diagnostics.csv).
