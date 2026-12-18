package io.github.crosis47.papermcdash;

import org.bukkit.plugin.Plugin;
import org.bukkit.plugin.PluginManager;

import java.util.Comparator;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.ThreadLocalRandom;
import java.util.concurrent.TimeUnit;
import java.util.logging.Logger;

/** Main-thread wall-clock sampling. Only aggregate counts leave this class. */
final class TickProfiler implements AutoCloseable {
    record Entry(String plugin, int hits, String method, int methodHits) {}
    record Profile(long start, long end, boolean running, boolean manual, int samples, List<Entry> top) {}

    private final Thread main = Thread.currentThread();
    private final ExecutorService worker = Executors.newSingleThreadExecutor(
            Thread.ofPlatform().daemon().name("PaperMCDash sampler").factory());
    private final Logger logger;
    private volatile Profile latest;
    private long nextCapture;
    private int slowReadings;
    private int healthyReadings;
    private boolean captured;

    TickProfiler(Logger logger) {
        this.logger = logger;
    }

    Profile observe(boolean slow, PluginManager plugins) {
        // One-minute TPS can stay low after tick times recover. Preserve the
        // first capture rather than overwriting it with a mostly idle one.
        if (slow) {
            healthyReadings = 0;
            if (++slowReadings >= 2 && !captured) captured = start(plugins, false, 8);
        } else {
            slowReadings = 0;
            if (++healthyReadings >= 3) captured = false;
        }
        return latest;
    }

    // Called only on the server thread. Don't query Bukkit from the sampler.
    boolean start(PluginManager plugins, boolean manual, int seconds) {
        long now = System.nanoTime();
        if (latest != null && (latest.running || now - nextCapture < 0)) return false;
        Map<String, String> owners = new HashMap<>();
        for (Plugin plugin : plugins.getPlugins()) {
            if (!plugin.isEnabled()) continue;
            String loader = plugin.getClass().getClassLoader().getName();
            if (loader == null || loader.isBlank() || loader.equals("app") || loader.equals("platform")) continue;
            // A shared loader name cannot identify a single plugin.
            owners.merge(loader, plugin.getName(), (a, b) -> "");
        }
        owners.values().removeIf(String::isEmpty);
        nextCapture = now + TimeUnit.MINUTES.toNanos(1);
        long start = System.currentTimeMillis();
        latest = new Profile(start, start, true, manual, 0, List.of());
        worker.execute(() -> capture(start, owners, manual, seconds));
        return true;
    }

    private void capture(long start, Map<String, String> owners, boolean manual, int seconds) {
        var counts = new HashMap<String, Counts>();
        long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(seconds);
        int samples = 0;
        try {
            while (System.nanoTime() - deadline < 0 && samples < 400) {
                // Jitter prevents sampling the same part of every 50 ms tick.
                Thread.sleep(seconds == 30 ? ThreadLocalRandom.current().nextInt(70, 91)
                        : ThreadLocalRandom.current().nextInt(18, 33));
                StackTraceElement[] stack = main.getStackTrace();
                if (stack.length == 0) continue;
                samples++;
                for (StackTraceElement frame : stack) {
                    String owner = owners.get(frame.getClassLoaderName());
                    if (owner == null) continue;
                    String name = frame.getClassName();
                    String method = name.substring(name.lastIndexOf('.') + 1) + "." + frame.getMethodName();
                    if (method.length() > 96) method = method.substring(0, 96);
                    counts.computeIfAbsent(owner, key -> new Counts()).add(method);
                    break; // Attribute each stack to the innermost identifiable plugin only.
                }
                if (samples % 20 == 0) latest = snapshot(start, manual, true, samples, counts);
            }
        } catch (InterruptedException stop) {
            Thread.currentThread().interrupt();
        } catch (RuntimeException error) {
            logger.warning("Main-thread sampling stopped: " + error.getClass().getSimpleName());
        } finally {
            latest = snapshot(start, manual, false, samples, counts);
        }
    }

    private static Profile snapshot(long start, boolean manual, boolean running, int samples, Map<String, Counts> counts) {
        var top = counts.entrySet().stream().map(e -> e.getValue().entry(e.getKey()))
                .sorted(Comparator.comparingInt(Entry::hits).reversed().thenComparing(Entry::plugin))
                .limit(5).toList();
        return new Profile(start, System.currentTimeMillis(), running, manual, samples, top);
    }

    private static final class Counts {
        final Map<String, Integer> methods = new HashMap<>();
        int hits;

        void add(String method) {
            hits++;
            methods.merge(method, 1, Integer::sum);
        }

        Entry entry(String plugin) {
            var best = methods.entrySet().stream().max(Map.Entry.comparingByValue()).orElseThrow();
            return new Entry(plugin, hits, best.getKey(), best.getValue());
        }
    }

    @Override
    public void close() {
        worker.shutdownNow();
    }
}
