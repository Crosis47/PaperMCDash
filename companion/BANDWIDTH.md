# Companion bandwidth sampling

The existing telemetry worker samples bandwidth when history is due (about once per second). It sums per-interface byte deltas and converts each direction to bits per second using actual elapsed monotonic time. Empty sets, changes in names or indices, falling or negative counters, and intervals outside (0, 5 seconds] produce a gap. A failed read clears the baseline so recovery needs two good samples. No interface identifiers are exported.

Linux uses the JDK interface list and the hardware-address filter used by OSHI 6.9.0 with local interfaces excluded. This keeps virtual adapters visible and detects replacement under the same name without constructing OSHI objects. The reader streams the namespace's /proc/net/dev through one reusable 8 KiB buffer, parsing receive and transmit bytes without splitting every field into strings. If that table is unavailable or incomplete it reads both byte files for every selected interface under /sys/class/net. This avoids OSHI's Linux behavior of returning zero on some file errors. Both views must refer to the container's network namespace. No host mounts or extra privileges are required with normal procfs access.

Other systems keep OSHI objects for 30 samples, refreshing attributes every sample. An empty discovery or failed refresh forces discovery next time. An addition or rename can take up to 30 samples to appear if the cached objects still refresh successfully. The sampler owns no threads or open files between samples. Dashboard reload keeps the worker and baseline. Plugin shutdown stops the existing worker.

## Reproduce

Use a HotSpot JDK 21 or newer and the companion's Maven dependencies. Run from the companion directory on a stable network with at least one eligible interface. The validation step on Linux requires readable sysfs counters for comparison.

~~~sh
mvn test-compile dependency:build-classpath -Dmdep.outputFile=target/bandwidth.cp
java -Xms128m -Xmx128m -cp "target/test-classes:target/classes:$(cat target/bandwidth.cp)" io.github.crosis47.papermcdash.BandwidthBenchmark
~~~

In PowerShell use the same Maven goals with the property quoted, then run

~~~powershell
java -Xms128m -Xmx128m -cp "target/test-classes;target/classes;$(Get-Content target/bandwidth.cp -Raw)" io.github.crosis47.papermcdash.BandwidthBenchmark
~~~

The benchmark warms each path for 500 calls and times 3,000 back-to-back samples. The original control uses fresh OSHI discovery and the shared rate calculation. The cached control measures updateAttributes alone, omitting aggregation. ThreadMXBean measures calling-thread allocation and CPU. Heap change is whole-JVM used heap after requested GC minus the post-warmup GC baseline. It measures net growth, is sensitive to JVM noise and excludes native memory. Zero growth does not mean zero working memory. The harness checks 20 further snapshots against fresh OSHI interface sets and bracketing counters. On Linux it also brackets independent sysfs reads with OSHI.

## Local results

Java 26.0.2.1, OSHI 6.9.0, JNA 5.17.0, 128 MiB heap. Each row returned 3,000 usable results. These figures measure the sampler in isolation. They do not predict total Paper allocation or replace production profiling.

| Platform and eligible interfaces | Path | B/sample | Wall µs/sample | CPU µs/sample | Heap change B |
| --- | --- | ---: | ---: | ---: | ---: |
| Debian WSL2, 1 | Original | 345229 | 232.33 | 226.73 | +29504 |
| | Cached update only | 334468 | 91.99 | 89.61 | +48 |
| | Companion | 2208 | 26.42 | 26.42 | 0 |
| Isolated Linux namespace, 2 veth | Original | 685984 | 383.30 | 370.51 | +12960 |
| | Cached update only | 665776 | 175.76 | 169.41 | 0 |
| | Companion | 2408 | 27.51 | 27.37 | 0 |
| Windows, 31 | Original | 785542 | 9833.56 | 6098.96 | +2688 |
| | Cached update only | 637636 | 2292.40 | 1619.79 | +2760 |
| | Companion | 666401 | 2363.30 | 1687.50 | 0 |

Caching alone saved about 3% of Linux allocation because each OSHI refresh still reads many individual files. Bulk reads saved 99.4% on the single-interface Linux run and 99.6% with two virtual interfaces. Windows retained OSHI for portability and saved 15.2% allocation and 72.3% CPU time.
