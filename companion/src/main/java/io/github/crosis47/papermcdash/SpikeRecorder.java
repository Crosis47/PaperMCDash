package io.github.crosis47.papermcdash;

import com.google.gson.Gson;
import jdk.jfr.consumer.RecordedEvent;
import jdk.jfr.consumer.RecordingStream;
import org.bukkit.plugin.Plugin;

import java.lang.management.ManagementFactory;
import java.lang.management.ThreadMXBean;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.time.Duration;
import java.util.*;
import java.util.concurrent.*;
import java.util.logging.Logger;

/** Bounded flight recorder. Only the tick boundary and CPU counters run on Paper's thread. */
final class SpikeRecorder implements AutoCloseable {
    record Mark(long number, long start, long nanos, long cpu) {}
    record End(Mark mark, long end, double ms, Double cpuMs) {}
    record PathSample(String thread, String state, String event, String plugin, List<String> frames, Long owner,
                      boolean lockInfoUnavailable) {
        PathSample(String thread, String state, String event, String plugin, List<String> frames, Long owner) {
            this(thread, state, event, plugin, frames, owner, false);
        }
    }
    record Sampling(boolean hybrid, int escalationMs) {
        boolean lightweight(long age, Thread.State state) {
            return hybrid && age < escalationMs * 1_000_000L && state == Thread.State.RUNNABLE;
        }
    }
    private record Blocker(long owner, String state, String lock, long blockedCount, long waitedCount) {}
    private Blocker captured;
    private volatile Sampling sampling = new Sampling(false, 30);

    void sampling(Sampling settings) { sampling = settings; }
    record Hit(long start, long end, long tick, PathSample path, double cpu) {}
    record Trace(PathSample path, int hits, double offsetMs, double lastMs, double overlapMs, double sampledCpuMs) {}
    record Spike(long number, long time, double ms, Double cpuMs, double gcMs, boolean jfr,
                 TickMetrics.Neighbors before, TickMetrics.Neighbors after, SparkContext.Snapshot spark, List<Trace> traces) {}
    record Archive(long updated, boolean jfr, List<Spike> spikes) {}

    private final SparkContext spark = new SparkContext();
    private final Thread serverThread = Thread.currentThread();
    private final long main = serverThread.threadId();
    private final ThreadMXBean bean = ManagementFactory.getThreadMXBean();
    private final Map<String,String> owners = new HashMap<>();
    private final SqlAttribution packages = new SqlAttribution();
    private final ArrayBlockingQueue<End> pending = new ArrayBlockingQueue<>(128);
    private final ArrayBlockingQueue<Hit> events = new ArrayBlockingQueue<>(8192);
    private final ArrayDeque<Hit> ring = new ArrayDeque<>();
    private final ArrayList<Spike> saved = new ArrayList<>();
    private final ScheduledExecutorService sampler = Executors.newSingleThreadScheduledExecutor(
            Thread.ofPlatform().daemon().name("PaperMCDash tick sampler").factory());
    private final Path file;
    private final Logger logger;
    private final Gson gson = new Gson();
    private volatile Mark active;
    private Mark last;
    private long lastCpu, published, nextSparkRefresh;
    private RecordingStream stream;
    private boolean failed;

    SpikeRecorder(Path folder, Plugin[] plugins, Logger logger) {
        this.file = folder.resolve("spikes.json");
        this.logger = logger;
        for (Plugin p : plugins) {
            String name = p.getClass().getClassLoader().getName();
            if (name != null && !name.isBlank() && !name.equals("app") && !name.equals("platform"))
                owners.merge(name, p.getName(), (a,b) -> "");
            packages.register(p.getName(), p.getClass());
        }
    }

    // Start and close on the telemetry executor, in order with archive writes.
    void start() {
        try {
            stream = new RecordingStream();
            stream.setMaxAge(Duration.ofSeconds(20));
            stream.setMaxSize(32L << 20);
            stream.enable("jdk.ExecutionSample").withPeriod(Duration.ofMillis(10)).withStackTrace();
            stream.onEvent("jdk.ExecutionSample", this::recordEvent);
            stream.enable("jdk.GCPhasePause").withoutStackTrace();
            stream.onEvent("jdk.GCPhasePause", this::recordEvent);
            for (String event : List.of("jdk.JavaMonitorEnter","jdk.JavaMonitorWait","jdk.ThreadPark",
                    "jdk.ThreadSleep","jdk.FileRead","jdk.FileWrite","jdk.SocketRead","jdk.SocketWrite")) {
                stream.enable(event).withThreshold(Duration.ofMillis(10)).withStackTrace();
                stream.onEvent(event, this::recordEvent);
            }
            stream.startAsync();
        } catch (RuntimeException | LinkageError ex) {
            if (stream != null) stream.close();
            stream = null;
            logger.warning("Spike profiler running without Flight Recorder events.");
        }
        sampler.scheduleWithFixedDelay(this::sample, 5, 10, TimeUnit.MILLISECONDS);
    }

    private long cpu() {
        return bean.isCurrentThreadCpuTimeSupported() && bean.isThreadCpuTimeEnabled() ? bean.getCurrentThreadCpuTime() : -1;
    }
    void begin(long number) {
        active = new Mark(number, System.currentTimeMillis(), System.nanoTime(), cpu());
    }
    void end(long number, double ms) {
        Mark m = active;
        active = null;
        if (m == null || m.number != number || ms <= 50) return;
        long endCpu = cpu();
        pending.offer(new End(m, System.currentTimeMillis(), ms,
                m.cpu >= 0 && endCpu >= m.cpu ? (endCpu - m.cpu) / 1e6 : null));
    }

    private static String label(String value) {
        if (value == null) return "";
        int address = value.indexOf("0x");
        if (address > 0 && value.substring(0, address).contains("$$Lambda")) {
            int method = value.indexOf('.', address);
            if (method > 0) value = value.substring(0, address-1) + value.substring(method);
        }
        return value.substring(0, Math.min(value.length(), 160));
    }
    void sample() {
        Mark m = active;
        if (m == null) return;
        long age = System.nanoTime() - m.nanos;
        if (age < 3_000_000) return;
        Sampling mode = sampling;
        try {
            StackTraceElement[] frames = null;
            if (mode.hybrid && mode.lightweight(age, serverThread.getState())) {
                frames = serverThread.getStackTrace();
                if (active != m) return;
                // A wait may have begun while the stack was being copied.
                if (!mode.lightweight(System.nanoTime() - m.nanos, serverThread.getState())) frames = null;
            }
            var info = frames == null ? bean.getThreadInfo(main, 48) : null;
            if (info != null) frames = info.getStackTrace();
            long cpu = m.cpu < 0 ? -1 : bean.getThreadCpuTime(main);
            long at = System.currentTimeMillis();
            if (frames == null || frames.length == 0 || active != m) return;
            if (last != m) captured = null;
            long previous = last == m ? lastCpu : m.cpu;
            last = m;
            lastCpu = cpu;
            var path = stack(frames, info, "main", "wall");
            events.offer(new Hit(at, at, m.number, path, previous >= 0 && cpu > previous ? (cpu - previous)/1e6 : 0));
            if (path.owner == null || path.owner == main) {
                captured = null;
                return;
            }
            Blocker blocker = mode.hybrid ? new Blocker(path.owner, path.state, info.getLockName(),
                    info.getBlockedCount(), info.getWaitedCount()) : null;
            if (blocker != null && blocker.equals(captured)) return;
            captured = null;
            if (active != m) return;
            var owner = bean.getThreadInfo(path.owner, 48);
            long ownerAt = System.currentTimeMillis();
            if (active == m && owner != null && owner.getStackTrace().length > 0) {
                if (events.offer(new Hit(ownerAt, ownerAt, m.number,
                        stack(owner.getStackTrace(), owner, "worker-" + path.owner, "LockOwnerSample"), 0)))
                    captured = blocker;
            }
        } catch (RuntimeException ignored) { /* Thread may disappear during shutdown. */ }
    }

    private PathSample stack(StackTraceElement[] stack, java.lang.management.ThreadInfo info, String thread, String event) {
        var frames = new ArrayList<String>();
        String plugin = null;
        for (int i = 0; i < Math.min(48, stack.length); i++) {
            var frame = stack[i];
            String type = frame.getClassName();
            frames.add(label(type + "." + frame.getMethodName()));
            if (plugin == null) {
                String loader = frame.getClassLoaderName();
                plugin = owners.get(loader);
                if (plugin == null) plugin = packages.packageOwner(type);
            }
        }
        Collections.reverse(frames);
        return new PathSample(thread, info == null ? "RUNNABLE" : info.getThreadState().name(), event, label(plugin), frames,
                info != null && info.getLockOwnerId() > 0 ? info.getLockOwnerId() : null, info == null);
    }

    private void recordEvent(RecordedEvent event) {
        String kind = event.getEventType().getName().substring(4);
        long at = event.getStartTime().toEpochMilli();
        long end = event.getEndTime().toEpochMilli();
        if (kind.equals("GCPhasePause")) {
            events.offer(new Hit(at, end, 0, null, 0));
            return;
        }
        boolean execution = kind.equals("ExecutionSample");
        if (!execution && end-at < 10) return;
        var thread = execution ? event.getThread("sampledThread") : event.getThread();
        if (thread == null || event.getStackTrace() == null) return;
        long id = thread.getJavaThreadId();
        if (execution == (id == main) || id <= 0) return;
        // Never serialize thread names, socket endpoints, file names or lock objects.
        var frames = new ArrayList<String>();
        String plugin = null;
        for (var f : event.getStackTrace().getFrames()) {
            if (f.getMethod() == null) continue;
            var method = f.getMethod();
            String type = method.getType().getName();
            if (type.startsWith("io.github.crosis47.papermcdash.SpikeRecorder")) return;
            if (plugin == null) plugin = packages.packageOwner(type);
            frames.add(label(type + "." + method.getName()));
            if (frames.size() == 48) break;
        }
        if (frames.isEmpty()) return;
        Collections.reverse(frames);
        var owner = kind.equals("JavaMonitorEnter") ? event.getThread("previousOwner") : null;
        var path = new PathSample(execution ? "worker-" + id : "main", execution ? "RUNNABLE" : "event",
                kind, label(plugin), frames, owner == null ? null : owner.getJavaThreadId());
        events.offer(new Hit(at, end, 0, path, 0));
    }

    static Spike correlate(End tick, Iterable<Hit> history, boolean jfr, TickMetrics metrics, SparkContext.Snapshot spark) {
        long start = tick.mark.start, end = tick.end;
        double gc = 0;
        Map<PathSample,Trace> paths = new LinkedHashMap<>();
        for (var hit : history) {
            if (hit.tick != 0 && hit.tick != tick.mark.number) continue;
            if (hit.end < start || hit.start > end || (hit.tick == 0 && hit.start == end)) continue;
            double overlap = Math.max(0, Math.min(hit.end,end) - Math.max(hit.start,start));
            if (hit.path == null) { gc += overlap; continue; }
            if (hit.end > hit.start && overlap == 0) continue;
            var prev = paths.get(hit.path);
            double first = Math.max(0,hit.start - start), last = Math.min(end,hit.end) - start;
            paths.put(hit.path, prev == null ? new Trace(hit.path,1,first,last,overlap,hit.cpu)
                    : new Trace(hit.path,prev.hits+1, Math.min(first,prev.offsetMs),Math.max(last,prev.lastMs),
                    prev.overlapMs + overlap, prev.sampledCpuMs + hit.cpu));
        }
        var blockers = new HashSet<String>();
        for (var path : paths.keySet()) if (path.thread.equals("main") && path.owner != null) blockers.add("worker-" + path.owner);
        var top = new ArrayList<Trace>();
        // Reserve room for the onset and the strongest detailed path even on long stalls.
        var early = paths.values().stream().filter(t -> t.path.lockInfoUnavailable)
                .min(Comparator.comparingDouble(Trace::offsetMs)).orElse(null);
        if (early != null) {
            top.add(early);
            paths.values().stream().filter(t -> t.path.event.equals("wall") && !t.path.lockInfoUnavailable)
                    .max(Comparator.comparing((Trace t) -> t.path.owner != null).thenComparingInt(Trace::hits))
                    .ifPresent(top::add);
        }
        for (Trace trace : top) paths.remove(trace.path);
        for (String group : List.of("wall","event","worker")) {
            paths.values().stream().filter(t -> group.equals(t.path.thread.equals("main") ?
                    (t.path.event.equals("wall") ? "wall" : "event") : "worker"))
                    .sorted(Comparator.comparingDouble((Trace t) -> (blockers.contains(t.path.thread) ? 100000 : 0) + t.overlapMs + t.hits).reversed())
                    .limit(group.equals("wall") ? 8 - top.size() : 4).forEach(top::add);
        }
        return new Spike(tick.mark.number,end,tick.ms,tick.cpuMs,gc,jfr,
                metrics.neighbors(tick.mark.number,true),metrics.neighbors(tick.mark.number,false),spark,top);
    }

    void publish(long now, TickMetrics metrics) {
        events.drainTo(ring);
        while (ring.size() > 8192 || !ring.isEmpty() && ring.peek().end < now-30_000) ring.removeFirst();
        boolean changed = saved.removeIf(s -> now-s.time > 600_000);
        // JFR delivers in chunks. Wait for late events before freezing the tick.
        while (pending.peek() != null && pending.peek().end <= now-3000) {
            End tick = pending.remove();
            if (now-tick.end <= 600_000) saved.add(correlate(tick, ring, stream != null, metrics, spark.read(tick.end, now)));
            changed = true;
        }
        // Native spark can publish a bucket only after rotating its profiler job.
        // Preserve the original 10-second statistics when adding a late call tree.
        if (now >= nextSparkRefresh) {
            nextSparkRefresh = now + 15000;
            for (int i = 0; i < saved.size(); i++) {
                Spike s = saved.get(i);
                if (s.spark == null || s.spark.background() != null || now-s.time > 120000) continue;
                var updated = spark.read(s.time, now);
                if (updated == null || updated.background() == null) continue;
                var context = new SparkContext.Snapshot(s.spark.observed(), s.spark.tps10s(),
                        s.spark.meanMs10s(), s.spark.maxMs10s(), updated.background());
                saved.set(i, new Spike(s.number,s.time,s.ms,s.cpuMs,s.gcMs,s.jfr,s.before,s.after,context,s.traces));
                changed = true;
            }
        }
        if (!changed && now-published < 15_000) return;
        // Preserve both recent ticks and the largest spikes during sustained lag.
        while (saved.size() > 24) {
            int smallest = 0;
            for (int i=1; i<saved.size()-12; i++) if (saved.get(i).ms <= saved.get(smallest).ms) smallest=i;
            saved.remove(smallest);
        }
        try {
            Files.createDirectories(file.getParent());
            Path temp = Files.createTempFile(file.getParent(), "spikes-", ".tmp");
            try {
                Files.writeString(temp,gson.toJson(new Archive(now, stream != null, saved)));
                Files.move(temp,file,StandardCopyOption.REPLACE_EXISTING,StandardCopyOption.ATOMIC_MOVE);
                published = now;
                failed = false;
            } finally { Files.deleteIfExists(temp); }
        } catch (java.io.IOException ex) {
            if (!failed) logger.warning("Could not publish tick profiles: " + ex.getMessage());
            failed = true;
        }
    }

    @Override public void close() {
        sampler.shutdownNow();
        if (stream != null) stream.close();
        try { Files.deleteIfExists(file); } catch (java.io.IOException ignored) {}
    }
}
