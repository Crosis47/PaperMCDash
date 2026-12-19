package io.github.crosis47.papermcdash;

import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.*;

class SqlAttributionTest {
    private final SqlAttribution sql = new SqlAttribution();

    SqlAttributionTest() {
        sql.register("Plan", SqlAttributionTest.class);
        sql.identify(8, "Plan");
    }

    @Test void recognizesRelocatedDriversButNeverInfersSqlFromThreadAlone() {
        assertTrue(SqlAttribution.driver("org.mariadb.jdbc.client.StandardClient"));
        assertTrue(SqlAttribution.driver("plugin.shaded.com.mysql.cj.protocol.NativeSocketConnection"));
        assertTrue(SqlAttribution.driver("lib.org.mariadb.jdbc.Driver"));
        assertFalse(SqlAttribution.driver("plan.com.zaxxer.hikari.pool.HikariPool"));
        var driverOnly = sql.new Candidates();
        driverOnly.frame("org.mariadb.jdbc.Driver",8);
        assertEquals("unknown",driverOnly.resolve("HikariPool-1 connection adder").evidence());
    }

    @Test void pluginCodeAndShadedPool() {
        var shaded = sql.new Candidates();
        shaded.frame("plan.com.zaxxer.hikari.pool.HikariPool",8);
        assertEquals(new SqlAttribution.Match("Plan","loader"),shaded.resolve("pool-1-thread-2"));
        var direct = sql.new Candidates();
        direct.frame(getClass().getName(),8);
        assertEquals(new SqlAttribution.Match("Plan","package"),direct.resolve("Plan Connection Pool-1 housekeeper"));
    }

    @Test void onlyUnambiguousPluginNames() {
        var shared = sql.new Candidates();
        assertEquals(new SqlAttribution.Match("Plan","pool"),shared.resolve("Plan Connection Pool-2:connection-adder"));
        assertEquals(new SqlAttribution.Match("Plan","worker"),shared.resolve("[Plan] Database worker"));
        for (String name : new String[]{null,"Planet SQL","Server thread","pool-1-thread-2","HikariPool-1 housekeeper","Another-Plan"}) {
            assertEquals("unknown",shared.resolve(name).evidence());
        }
        sql.register("Plan-Extra",SqlAttributionTest.class);
        assertEquals("conflict",shared.resolve("Plan-Extra worker").evidence());
    }

    @Test void sharedOrConflictingEvidenceCannotClaimTraffic() {
        sql.register("Other",SqlAttributionTest.class);
        sql.identify(8,"Other");
        var shared = sql.new Candidates();
        shared.frame(getClass().getName(),8);
        assertEquals("unknown",shared.resolve(null).evidence());
        sql.identify(9,"Other");
        shared.frame("library.pool.Worker",9);
        assertEquals(new SqlAttribution.Match("Unattributed","conflict"),shared.resolve("Plan Connection Pool-1 housekeeper"));
        sql.identify(10,"Plan");
        shared.frame("library.shared.Task",10);
        assertEquals("conflict",shared.resolve(null).evidence());
    }
}
