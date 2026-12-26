package io.github.crosis47.papermcdash;

import java.io.IOException;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.function.Supplier;
import oshi.SystemInfo;
import oshi.hardware.NetworkIF;

// Called only by the telemetry worker. Interface identities stay local.
final class Bandwidth {
    record Rate(double rxBps, double txBps) {}
    record Bytes(long received, long sent, int index) {
        Bytes(long received, long sent) { this(received, sent, 0); }
    }

    interface Source {
        Map<String, Bytes> read() throws IOException;
    }

    private final Source source;
    private Map<String, Bytes> previous = Map.of();
    private long last;
    private boolean unsupported;

    Bandwidth() {
        this("Linux".equalsIgnoreCase(System.getProperty("os.name")) ? new BandwidthLinux() : new Portable());
    }

    Bandwidth(Source source) {
        this.source = source;
    }

    private static class Hardware {
        static final SystemInfo SYSTEM = new SystemInfo();
    }

    static final class Portable implements Source {
        private static final int REDISCOVER_SAMPLES = 30;
        private final Supplier<List<NetworkIF>> discover;
        private List<NetworkIF> interfaces;
        private int remaining;

        Portable() {
            this(() -> Hardware.SYSTEM.getHardware().getNetworkIFs(false));
        }

        Portable(Supplier<List<NetworkIF>> discover) {
            this.discover = discover;
        }

        @Override public Map<String, Bytes> read() throws IOException {
            var counters = new HashMap<String, Bytes>();
            if (remaining == 0) {
                interfaces = discover.get();
                remaining = REDISCOVER_SAMPLES;
            }
            // A failed update must force rediscovery on the next sample.
            int next = remaining - 1;
            remaining = 0;
            for (var nic : interfaces) {
                if (!nic.updateAttributes()) throw new IOException("Interface refresh failed");
                counters.put(nic.getName(), new Bytes(nic.getBytesRecv(), nic.getBytesSent(), nic.getIndex()));
            }
            if (!interfaces.isEmpty()) remaining = next;
            return counters;
        }
    }

    Rate sample() {
        if (unsupported) return null;
        try {
            return observe(source.read(), System.nanoTime());
        } catch (LinkageError unavailable) {
            unsupported = true;
        } catch (IOException | RuntimeException unavailable) {
            previous = Map.of();
        }
        return null;
    }

    Rate observe(Map<String, Bytes> current, long now) {
        var before = previous;
        previous = current;
        long elapsed = now - last;
        last = now;
        if (elapsed <= 0 || elapsed > 5_000_000_000L || current.isEmpty()
                || !before.keySet().equals(current.keySet())) return null;
        double rx = 0, tx = 0;
        for (var entry : current.entrySet()) {
            var a = before.get(entry.getKey());
            var b = entry.getValue();
            if (a.index != b.index || a.received < 0 || a.sent < 0
                    || b.received < a.received || b.sent < a.sent) return null;
            rx += b.received - a.received;
            tx += b.sent - a.sent;
        }
        double bitsPerSecond = 8e9 / elapsed;
        return new Rate(rx * bitsPerSecond, tx * bitsPerSecond);
    }
}
