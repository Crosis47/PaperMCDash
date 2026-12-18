package io.github.crosis47.papermcdash;

import java.util.Map;
import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.*;

class BandwidthTest {
    @Test void ratesAndDiscontinuities() {
        var meter = new Bandwidth();
        var first = Map.of("a", new Bandwidth.Bytes(500, 100), "b", new Bandwidth.Bytes(200, 10));
        var next = Map.of("a", new Bandwidth.Bytes(600, 120), "b", new Bandwidth.Bytes(300, 40));
        assertNull(meter.observe(first, 0));
        assertEquals(new Bandwidth.Rate(800, 200), meter.observe(next, 2_000_000_000L));
        assertEquals(new Bandwidth.Rate(0, 0), meter.observe(next, 3_000_000_000L));
        assertNull(meter.observe(first, 4_000_000_000L));
        assertNull(meter.observe(next, 12_000_000_000L));
        assertNull(meter.observe(Map.of("a", next.get("a")), 13_000_000_000L));
        assertNull(meter.observe(Map.of(), 14_000_000_000L));
    }
}
