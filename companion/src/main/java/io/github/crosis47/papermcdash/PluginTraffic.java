package io.github.crosis47.papermcdash;

import jdk.jfr.consumer.RecordedEvent;
import jdk.jfr.consumer.RecordingStream;
import org.bukkit.Server;

import java.time.Duration;
import java.util.*;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicLongArray;
import java.util.logging.Logger;

/** Channel registrations are hints. Socket attribution requires a matching stack frame. */
final class PluginTraffic implements AutoCloseable {
    record Snapshot(Map<String, String> owners, Map<String, long[]> sockets, long intervalMs) {}
    private final Map<String, AtomicLongArray> totals = new ConcurrentHashMap<>();
    private final Map<String, long[]> prior = new HashMap<>();
    private final Map<String, String> packages = new HashMap<>();
    private volatile Map<String, String> owners = Map.of();
    private RecordingStream stream;
    private long last;

    void discover(Server server) {
        var names = new HashMap<String, String>();
        var messenger = server.getMessenger();
        for (var plugin : server.getPluginManager().getPlugins()) {
            if (!plugin.isEnabled()) continue;
            String name = plugin.getName();
            String path = plugin.getClass().getPackageName();
            if (path.contains(".")) packages.merge(path, name, (a,b) -> "Shared package");
            for (var id : messenger.getOutgoingChannels(plugin)) names.merge(id, name, PluginTraffic::merge);
            for (var id : messenger.getIncomingChannels(plugin)) names.merge(id, name, PluginTraffic::merge);
        }
        owners = Map.copyOf(names);
    }

    private static String merge(String a, String b) { return a.equals(b) ? a : "Shared channel"; }

    void setEnabled(boolean enabled, Logger logger) {
        if (!enabled) {
            if (stream != null) close();
            return;
        }
        if (stream != null) return;
        try {
            stream = new RecordingStream();
            stream.setMaxAge(Duration.ofSeconds(15));
            stream.setMaxSize(16L << 20);
            stream.enable("jdk.SocketRead").withThreshold(Duration.ZERO).withStackTrace();
            stream.enable("jdk.SocketWrite").withThreshold(Duration.ZERO).withStackTrace();
            stream.onEvent("jdk.SocketRead", e -> account(e, 0, "bytesRead"));
            stream.onEvent("jdk.SocketWrite", e -> account(e, 1, "bytesWritten"));
            stream.startAsync();
        } catch (RuntimeException | LinkageError unavailable) {
            close();
            logger.warning("JFR socket counters unavailable. Player traffic remains enabled.");
        }
    }

    private void account(RecordedEvent event, int direction, String field) {
        long bytes = event.getLong(field);
        var trace = event.getStackTrace();
        if (bytes <= 0 || trace == null) return;
        String owner = null;
        boolean sql = false, http = false;
        for (var frame : trace.getFrames()) {
            String type = frame.getMethod().getType().getName();
            if (type.startsWith("de.bluecolored.bluemap.common.web.")) {
                owner = "BlueMap web";
                break;
            }
            if (type.startsWith("org.mariadb.jdbc.") || type.startsWith("com.mysql.")) sql = true;
            if (type.startsWith("jdk.internal.net.http.") || type.startsWith("sun.net.www.protocol.http.")
                    || type.startsWith("okhttp3.")) http = true;
            if (owner == null && !type.startsWith("java.") && !type.startsWith("jdk.") && !type.startsWith("sun.")) {
                for (int i = type.lastIndexOf('.'); i > 0; i = type.lastIndexOf('.', i-1)) {
                    owner = packages.get(type.substring(0, i));
                    if (owner != null) break;
                }
            }
        }
        if (owner == null && !sql && !http) return;
        String label = owner == null ? "Unattributed" : owner;
        if (sql) label += " · SQL";
        else if (http) label += " · HTTP";
        totals.computeIfAbsent(label, k -> new AtomicLongArray(2)).addAndGet(direction, bytes);
    }

    Snapshot sample(long now, Collection<PlayerTraffic> players) {
        var names = new TreeMap<String, String>();
        for (var player : players) {
            var usage = player.usage();
            if (usage == null) continue;
            for (var id : usage.channels().keySet()) {
                String owner = owners.get(id);
                if (owner == null && id.startsWith("lss:")) owner = "VoxyServerSide (lss)";
                if (owner != null && names.size() < 128) names.put(id, owner);
            }
        }
        Map<String, long[]> sockets = null;
        if (stream != null) {
            sockets = new TreeMap<>();
            for (var entry : totals.entrySet()) {
                if (sockets.size() >= 128) break;
                var v = entry.getValue();
                long rx = v.get(0), tx = v.get(1);
                var before = prior.computeIfAbsent(entry.getKey(), k -> new long[2]);
                sockets.put(entry.getKey(), new long[]{rx-before[0], tx-before[1], rx, tx});
                before[0] = rx;
                before[1] = tx;
            }
        }
        long ms = last == 0 ? 1000 : Math.max(1, (now-last)/1_000_000L);
        last = now;
        return new Snapshot(names, sockets, ms);
    }

    @Override public void close() {
        if (stream != null) stream.close();
        stream = null;
        totals.clear();
        prior.clear();
        last = 0;
    }
}
