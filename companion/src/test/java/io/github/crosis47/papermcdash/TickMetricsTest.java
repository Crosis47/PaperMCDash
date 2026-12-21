package io.github.crosis47.papermcdash;

import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.assertEquals;

class TickMetricsTest {
    private TickMetrics.Stats snapshot(TickMetrics metrics) {
        return metrics.snapshot(metrics.sequence(), System.currentTimeMillis(), System.nanoTime(),
                20, 20, 0, false, false);
    }

    @Test void consistencyIncludesTicksOutsideTheGraph() {
        var metrics = new TickMetrics();
        for (double ms : new double[]{51, 55, 50, 53, 60, 85}) metrics.record(ms);
        for (int i = 6; i < 1200; i++) metrics.record(12);
        var stats = snapshot(metrics);
        assertEquals(512, stats.ticks().size());
        assertEquals(new TickMetrics.Consistency(12, 12, 5, 3), stats.consistency());
        assertEquals(1200, stats.intervals().stream().mapToInt(TickMetrics.Interval::count).sum());
        assertEquals(5, stats.intervals().stream().mapToInt(TickMetrics.Interval::overBudget).sum());
        assertEquals(85, stats.intervals().stream().mapToDouble(TickMetrics.Interval::maxMs).max().orElseThrow());
        for (var interval : stats.intervals()) assertEquals(interval.start(), interval.peakEnd() / 10000 * 10000);
    }

    @Test void nearestRankAndExactBudget() {
        var metrics = new TickMetrics();
        metrics.record(50);
        assertEquals(new TickMetrics.Consistency(50, 50, 0, 0), snapshot(metrics).consistency());
        for (int i = 1; i <= 100; i++) if (i != 50) metrics.record(i);
        assertEquals(new TickMetrics.Consistency(95, 99, 50, 50), snapshot(metrics).consistency());
    }
}
