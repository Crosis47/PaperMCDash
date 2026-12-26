package io.github.crosis47.papermcdash;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Map;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

import static org.junit.jupiter.api.Assertions.*;
import static io.github.crosis47.papermcdash.Bandwidth.Bytes;

class BandwidthLinuxTest {
    @TempDir Path root;
    private static final String HEADER = "Inter-| Receive | Transmit\n face |bytes ...\n";
    private static final Map<String, Integer> SELECTED = Map.of("eth0", 7);

    private static String row(String name, String rx, long tx) {
        return "  " + name + ": " + rx + " 2 3 4 5 6 7 8    " + tx + " 10 11 12 13 14 15 16\n";
    }

    @Test void multipleBuffersFilteringAndUnsignedCounters() throws Exception {
        Path dev = root.resolve("dev");
        var reader = new BandwidthLinux(dev, root);
        var table = new StringBuilder(HEADER).append(row("lo", "200", 300));
        for (int i = 0; i < 400; i++) table.append(row("veth" + i, "10000000000", i));
        table.append(row("eth0", "18446744073709551615", 12345678901L));
        Files.writeString(dev, table);
        var selected = new java.util.HashMap<>(SELECTED);
        for (int i = 0; i < 400; i++) selected.put("veth" + i, i + 8);
        var result = reader.read(selected);
        assertEquals(selected.keySet(), result.keySet());
        for (int i = 0; i < 400; i++) assertEquals(new Bytes(10000000000L, i, i + 8), result.get("veth" + i));
        assertEquals(new Bytes(-1, 12345678901L, 7), result.get("eth0"));
    }

    @Test void missingOrMalformedProcUsesCompleteSysfsSnapshot() throws Exception {
        Path dev = root.resolve("dev");
        var reader = new BandwidthLinux(dev, root);
        Path stats = Files.createDirectories(root.resolve("eth0/statistics"));
        Files.writeString(stats.resolve("rx_bytes"), "9223372036854775807\n");
        Files.writeString(stats.resolve("tx_bytes"), "999\n");
        var expected = Map.of("eth0", new Bytes(Long.MAX_VALUE, 999, 7));
        assertEquals(expected, reader.read(SELECTED));
        for (String bad : new String[] {"", "eth0: 12 34\n", row("eth0", "bad", 1),
                row("eth0", "18446744073709551616", 2), row("eth0", "9", 1).stripTrailing(),
                row("eth0", "5", 6).repeat(2), row("other", "1", 2)}) {
            Files.writeString(dev, HEADER + bad);
            assertEquals(expected, reader.read(SELECTED));
        }
        Files.delete(stats.resolve("tx_bytes"));
        assertThrows(IOException.class, () -> reader.read(SELECTED));
        Files.writeString(dev, HEADER + row("eth0", "42", 64));
        assertEquals(Map.of("eth0", new Bytes(42, 64, 7)), reader.read(SELECTED));
    }

    @Test void failedReadClearsBaseline() throws Exception {
        Path dev = root.resolve("dev");
        var reader = new BandwidthLinux(dev, root);
        var meter = new Bandwidth(() -> reader.read(SELECTED));
        Files.writeString(dev, HEADER + row("eth0", "10", 11));
        assertNull(meter.sample());
        assertEquals(new Bandwidth.Rate(0, 0), meter.sample());
        Files.delete(dev);
        assertNull(meter.sample());
        Files.writeString(dev, HEADER + row("eth0", "1000000", 500000));
        assertNull(meter.sample());
        assertEquals(new Bandwidth.Rate(0, 0), meter.sample());
    }

    @Test void topologyAndWrapRestartTheInterval() {
        var meter = new Bandwidth();
        var first = Map.of("eth0", new Bytes(1, 2, 7));
        var renamed = Map.of("eth1", new Bytes(11, 22, 7));
        var replaced = Map.of("eth1", new Bytes(111, 222, 8));
        assertNull(meter.observe(first, 0));
        assertNull(meter.observe(renamed, 1000000000L));
        assertNull(meter.observe(replaced, 2000000000L));
        assertNull(meter.observe(Map.of("eth1", new Bytes(-1, 223, 8)), 3000000000L));
        assertNull(meter.observe(replaced, 4000000000L));
        assertEquals(new Bandwidth.Rate(80, 16),
                meter.observe(Map.of("eth1", new Bytes(121, 224, 8)), 5000000000L));
    }
}
