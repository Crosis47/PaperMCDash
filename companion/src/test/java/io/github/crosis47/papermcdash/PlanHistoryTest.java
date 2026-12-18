package io.github.crosis47.papermcdash;

import java.sql.DriverManager;
import java.util.UUID;
import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.*;

class PlanHistoryTest {
    @Test void serverScopeWindowAndFreshness() throws Exception {
        var server = UUID.randomUUID();
        long now = 100 * 60_000L;
        try (var db = DriverManager.getConnection("jdbc:sqlite::memory:"); var sql = db.createStatement()) {
            sql.execute("CREATE TABLE plan_servers (id INTEGER, uuid TEXT)");
            sql.execute("CREATE TABLE plan_tps (server_id INTEGER, date INTEGER, players_online INTEGER, entities INTEGER, chunks_loaded INTEGER, tps REAL)");
            sql.execute("INSERT INTO plan_servers VALUES (1, '" + server + "'), (2, 'other')");
            sql.execute("INSERT INTO plan_tps VALUES (2, 5940000, 90, 900, 900, 10), (1, 5880000, 8, 800, 400, 16)");
            try (var query = db.prepareStatement(PlanHistory.SQL)) {
                assertNull(PlanHistory.read(query, UUID.randomUUID(), now));
                assertNull(PlanHistory.read(query, server, now).average());
                for (int i : new int[]{3, 4, 5, 6, 62, 63}) {
                    sql.execute("INSERT INTO plan_tps VALUES (1, " + (now - i * 60_000L) + ", 3, 100, 50, 20)");
                }
                assertEquals(new PlanHistory.Sample(now - 60_000, 8, 800, 400, 16,
                        new PlanHistory.Average(5, 3, 100, 50, 20)), PlanHistory.read(query, server, now));
                assertNull(PlanHistory.read(query, server, now + 180_000));
            }
        }
    }
}
