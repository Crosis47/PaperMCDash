package io.github.crosis47.papermcdash;

import java.io.FileInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.NetworkInterface;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.util.HashMap;
import java.util.Map;

import static io.github.crosis47.papermcdash.Bandwidth.Bytes;

final class BandwidthLinux implements Bandwidth.Source {
    private final Path proc;
    private final Path sys;
    private final byte[] buffer = new byte[8192];

    BandwidthLinux() {
        this(Path.of("/proc/net/dev"), Path.of("/sys/class/net"));
    }

    BandwidthLinux(Path proc, Path sys) {
        this.proc = proc;
        this.sys = sys;
    }

    @Override public Map<String, Bytes> read() throws IOException {
        // Match OSHI 6.9 getNetworkIFs(false), including bridges and veth devices.
        // JDK metadata is cheap enough to catch same-name replacements every sample.
        var selected = new HashMap<String, Integer>();
        var interfaces = NetworkInterface.getNetworkInterfaces();
        while (interfaces.hasMoreElements()) {
            var nic = interfaces.nextElement();
            if (nic.getHardwareAddress() != null) selected.put(nic.getName(), nic.getIndex());
        }
        return read(selected);
    }

    Map<String, Bytes> read(Map<String, Integer> selected) throws IOException {
        var counters = new HashMap<String, Bytes>();
        try (var in = new FileInputStream(proc.toFile())) {
            parse(in, selected, counters);
            if (counters.size() != selected.size()) throw new IOException("Missing network counters");
        } catch (IOException | SecurityException | NumberFormatException unavailable) {
            // Both kernel views expose the same byte counters. OSHI's Linux reader
            // substitutes zero for unreadable files, which can spike on recovery.
            counters.clear();
            for (var nic : selected.entrySet()) {
                Path stats = sys.resolve(nic.getKey()).resolve("statistics");
                counters.put(nic.getKey(), new Bytes(counter(stats.resolve("rx_bytes")),
                        counter(stats.resolve("tx_bytes")), nic.getValue()));
            }
        }
        return counters;
    }

    private long counter(Path path) throws IOException {
        try (var in = new FileInputStream(path.toFile())) {
            int n = in.readNBytes(buffer, 0, 32);
            if (n < 2 || buffer[n - 1] != '\n') throw new IOException("Incomplete byte counter");
            return Long.parseUnsignedLong(new String(buffer, 0, n - 1, StandardCharsets.US_ASCII));
        }
    }

    private void parse(InputStream in, Map<String, Integer> selected, Map<String, Bytes> counters)
            throws IOException {
        int pending = 0, headers = 2;
        while (true) {
            int n = in.read(buffer, pending, buffer.length - pending);
            if (n < 0) break;
            int end = pending + n, start = 0;
            for (int i = pending; i < end; i++) {
                if (buffer[i] != '\n') continue;
                if (headers > 0) headers--;
                else row(new String(buffer, start, i - start, StandardCharsets.UTF_8), selected, counters);
                start = i + 1;
            }
            pending = end - start;
            if (pending == buffer.length) throw new IOException("Oversized network row");
            if (pending > 0) System.arraycopy(buffer, start, buffer, 0, pending);
        }
        if (pending != 0 || headers != 0) throw new IOException("Incomplete network table");
    }

    private static void row(String line, Map<String, Integer> selected, Map<String, Bytes> counters)
            throws IOException {
        int colon = line.lastIndexOf(':');
        if (colon < 1) throw new IOException("Invalid network row");
        String name = line.substring(0, colon).stripLeading();
        Integer index = selected.get(name);
        if (index == null) return;
        int pos = colon + 1;
        long rx = 0, tx = 0;
        // Eight receive fields followed by eight transmit fields. Parse in place.
        for (int field = 0; field < 16; field++) {
            while (pos < line.length() && line.charAt(pos) <= ' ') pos++;
            int start = pos;
            while (pos < line.length() && line.charAt(pos) > ' ') pos++;
            if (start == pos) throw new IOException("Short network row");
            if (field == 0) rx = Long.parseUnsignedLong(line, start, pos, 10);
            if (field == 8) tx = Long.parseUnsignedLong(line, start, pos, 10);
        }
        if (counters.put(name, new Bytes(rx, tx, index)) != null)
            throw new IOException("Duplicate network row");
    }
}
