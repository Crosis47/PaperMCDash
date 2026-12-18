package io.github.crosis47.papermcdash;

import com.djrapitops.plan.query.QueryService;

import java.sql.PreparedStatement;
import java.sql.SQLException;
import java.util.UUID;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.logging.Logger;

final class PlanHistory implements AutoCloseable {
    record Average(int samples, double players, double entities, double chunks, double tps) {}
    record Sample(long time, int players, int entities, int chunks, double tps, Average average) {}

    static final String SQL = """
            SELECT t.date, t.players_online, t.entities, t.chunks_loaded, t.tps
            FROM plan_tps t JOIN plan_servers s ON s.id = t.server_id
            WHERE s.uuid = ? AND t.date BETWEEN ? AND ?
            ORDER BY t.date DESC LIMIT 64
            """;

    private final java.util.concurrent.ScheduledExecutorService worker = Executors.newSingleThreadScheduledExecutor(
            Thread.ofPlatform().daemon().name("PaperMCDash Plan history").factory());
    volatile Sample latest;
    private boolean failed;

    PlanHistory(Logger logger) {
        worker.scheduleWithFixedDelay(() -> {
            try {
                var service = QueryService.getInstance();
                var server = service.getServerUUID();
                if (server.isEmpty()) return;
                long now = System.currentTimeMillis();
                latest = service.query(SQL, stmt -> read(stmt, server.get(), now));
                failed = false;
            } catch (RuntimeException | LinkageError e) {
                latest = null;
                if (!failed) logger.warning("Plan history unavailable (" + e.getClass().getSimpleName()
                        + "). Live telemetry continues. Will retry automatically.");
                failed = true;
            }
        }, 5, 30, TimeUnit.SECONDS);
    }

    static Sample read(PreparedStatement stmt, UUID server, long now) throws SQLException {
        // Plan timestamps each minute at its start and records peak concurrent players.
        stmt.setString(1, server.toString());
        stmt.setLong(2, now - 64 * 60_000L);
        stmt.setLong(3, now - 60_000L);
        try (var rows = stmt.executeQuery()) {
            if (!rows.next()) return null;
            long end = rows.getLong(1) + 60_000;
            if (now - end > 180_000) return null;
            int players = rows.getInt(2), entities = rows.getInt(3), chunks = rows.getInt(4);
            double tps = rows.getDouble(5);
            int count = 0;
            double p = 0, e = 0, c = 0, t = 0;
            while (rows.next()) {
                long age = end - (rows.getLong(1) + 60_000);
                if (age > 3_600_000) break;
                if (age <= 0) continue;
                p += rows.getInt(2);
                e += rows.getInt(3);
                c += rows.getInt(4);
                t += rows.getDouble(5);
                count++;
            }
            var average = count < 5 ? null : new Average(count, p / count, e / count, c / count, t / count);
            return new Sample(end, players, entities, chunks, tps, average);
        }
    }

    @Override public void close() {
        worker.shutdownNow();
    }
}
