package io.github.crosis47.papermcdash;

import java.util.HashMap;
import java.util.Map;
import oshi.SystemInfo;

// Called only by the telemetry worker. Interface identities stay local.
final class Bandwidth {
    record Rate(double rxBps, double txBps) {}
    record Bytes(long received, long sent) {}
    private Map<String, Bytes> previous = Map.of();
    private long last;
    private boolean unsupported;

    private static class Hardware {
        static final SystemInfo SYSTEM = new SystemInfo();
    }

    Rate sample() {
        if (unsupported) return null;
        try {
            var counters = new HashMap<String, Bytes>();
            for (var nic : Hardware.SYSTEM.getHardware().getNetworkIFs(false)) {
                counters.put(nic.getName(), new Bytes(nic.getBytesRecv(), nic.getBytesSent()));
            }
            return observe(counters, System.nanoTime());
        } catch (LinkageError unavailable) {
            unsupported = true;
        } catch (RuntimeException unavailable) {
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
            if (a.received < 0 || a.sent < 0 || b.received < a.received || b.sent < a.sent) return null;
            rx += b.received - a.received;
            tx += b.sent - a.sent;
        }
        double bitsPerSecond = 8e9 / elapsed;
        return new Rate(rx * bitsPerSecond, tx * bitsPerSecond);
    }
}
