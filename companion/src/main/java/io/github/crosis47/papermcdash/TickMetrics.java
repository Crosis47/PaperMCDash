package io.github.crosis47.papermcdash;

import java.lang.management.ManagementFactory;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.concurrent.TimeUnit;

final class TickMetrics {
    record Window(int seconds, int count, double avg, double min, double max) {}
    record Tick(long number, long time, double ms) {}
    record Consistency(double p95, double p99, int overBudget, int longestRun) {}
    record Interval(long start, int count, int overBudget, double maxMs, long peakEnd) {}
    record Stats(double instant, double tps5, double tps5m, double tps15m, List<Window> windows,
                 List<Tick> ticks, Double cpu, Double process, long committed, int pingPlayers, boolean excludeLan,
                 Consistency consistency, List<Interval> intervals, int javaMajor, long initialHeap, int processors) {}

    // Single producer. Publish the cursor only after both primitive writes.
    private static final int SIZE = 4096;
    private final long[] times = new long[SIZE];
    private final double[] durations = new double[SIZE];
    private volatile long cursor;
    private final java.lang.management.OperatingSystemMXBean os = ManagementFactory.getOperatingSystemMXBean();
    private final long initialHeap = ManagementFactory.getMemoryMXBean().getHeapMemoryUsage().getInit();
    private long lastCPU, lastSystem, processTime;
    private Double cpu, process;

    void record(double ms) {
        long seq = cursor;
        int index = (int) seq & (SIZE - 1);
        times[index] = System.nanoTime();
        durations[index] = ms;
        cursor = seq + 1;
    }

    long sequence() { return cursor; }

    // Summarize the neighboring ticks without including the incident itself.
    record Neighbors(int count, double avgMs, double maxMs, int overBudget) {}
    Neighbors neighbors(long number, boolean before) {
        long latest = cursor;
        if (number <= 0 || number > latest || latest-number >= SIZE/2) return null;
        long first = before ? Math.max(1, number-40) : number+1;
        long last = before ? number-1 : Math.min(latest, number+40);
        if (first > last) return null;
        Summary result = new Summary();
        int slow = 0;
        for (long seq = first; seq <= last; seq++) {
            double duration = durations[(int)(seq-1) & (SIZE-1)];
            result.add(duration);
            if (duration > 50) slow++;
        }
        if (cursor-number >= SIZE/2) return null;
        return new Neighbors(result.count, result.sum/result.count, result.max, slow);
    }

    private static final class Summary {
        int count;
        double sum, min = Double.MAX_VALUE, max;
        void add(double value) {
            count++;
            sum += value;
            min = Math.min(min, value);
            max = Math.max(max, value);
        }
        Window window(int seconds) { return new Window(seconds, count, sum / count, min, max); }
    }

    // One background reader. Leave half the buffer free for concurrent writes.
    Stats snapshot(long seq, long wall, long now, double fiveMinutes, double fifteenMinutes, int pingPlayers, boolean excludeLan, boolean fullHistory) {
        if (seq == 0) return null;
        Summary five = new Summary(), ten = new Summary(), minute = new Summary();
        double[] samples = new double[SIZE / 2];
        int overBudget = 0, run = 0, longest = 0;
        // Keep individual-tick peaks beyond the short, overlapping chart batches.
        List<Interval> intervals = new ArrayList<>(7);
        long start = -1, peakEnd = 0;
        int count = 0, slow = 0;
        double peak = 0;
        // Overlap live batches. File snapshots also cover the entire delayed chart.
        long history = fullHistory ? 12_000_000_000L : 2_000_000_000L;
        List<Tick> ticks = new ArrayList<>(fullHistory ? 240 : 40);
        long newest = times[(int)(seq - 1) & (SIZE - 1)];
        long first = newest, firstFive = newest;
        int shortIntervals = 0, fiveTicks = 0;
        for (long s = seq - 1; s >= Math.max(0, seq - SIZE / 2); s--) {
            int i = (int)s & (SIZE - 1);
            long stamp = times[i];
            long age = newest - stamp;
            if (age >= 60_000_000_000L) break;
            double duration = durations[i];
            long end = wall - TimeUnit.NANOSECONDS.toMillis(now - stamp);
            if (age < history && ticks.size() < 512) ticks.add(new Tick(s + 1, end, duration));
            long bucket = end / 10_000 * 10_000;
            if (bucket != start) {
                if (count > 0) intervals.add(new Interval(start, count, slow, peak, peakEnd));
                start = bucket;
                count = slow = 0;
            }
            if (count++ == 0 || duration > peak) {
                peak = duration;
                peakEnd = end;
            }
            if (duration > 50) slow++;
            // Include the interval crossing the edge so a single slow tick
            // does not disappear from the short-term rate.
            if (newest - first < 500_000_000L) { first = stamp; shortIntervals++; }
            if (newest - firstFive < 5_000_000_000L) { firstFive = stamp; fiveTicks++; }
            if (age < 5_000_000_000L) five.add(duration);
            if (age < 10_000_000_000L) ten.add(duration);
            if (duration > 50) {
                overBudget++;
                longest = Math.max(longest, ++run);
            } else run = 0;
            samples[minute.count] = duration;
            minute.add(duration);
        }
        if (cursor - seq >= SIZE / 2 || five.count == 0) return null;
        intervals.add(new Interval(start, count, slow, peak, peakEnd));
        // Nearest-rank percentiles on the reader's copy, never on the tick thread.
        Arrays.sort(samples, 0, minute.count);
        var consistency = new Consistency(samples[(95 * minute.count - 1) / 100],
                samples[(99 * minute.count - 1) / 100], overBudget, longest);
        if (lastCPU == 0 || now - lastCPU >= 1_000_000_000L) {
            if (os instanceof com.sun.management.OperatingSystemMXBean bean) {
                // Windows process load counters can take longer than a tick.
                // Use elapsed process CPU time instead, normalized to all cores.
                long used = bean.getProcessCpuTime();
                if (lastCPU != 0 && processTime >= 0 && used >= processTime) {
                    process = percent(Math.min(1, (double)(used - processTime) / (now - lastCPU) / os.getAvailableProcessors()));
                }
                processTime = used;
                if (lastSystem == 0 || now - lastSystem >= 5_000_000_000L) {
                    lastSystem = now;
                    cpu = percent(bean.getCpuLoad());
                }
            }
            lastCPU = now;
        }
        return new Stats(rate(shortIntervals, newest-first), rate(fiveTicks, newest-firstFive), fiveMinutes, fifteenMinutes,
                List.of(five.window(5), ten.window(10), minute.window(60)), ticks.reversed(), cpu, process,
                Runtime.getRuntime().totalMemory(), pingPlayers, excludeLan, consistency, intervals.reversed(),
                Runtime.version().feature(), initialHeap, os.getAvailableProcessors());
    }

    private static double rate(int count, long elapsed) {
        return elapsed <= 0 ? 0 : Math.min(20, (count - 1) * 1_000_000_000.0 / elapsed);
    }

    private static Double percent(double value) { return value >= 0 && value <= 1 ? value * 100 : null; }
}
