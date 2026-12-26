package io.github.crosis47.papermcdash;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.charset.StandardCharsets;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;
import static org.junit.jupiter.api.Assertions.*;

class CompanionConfigTest {
    @TempDir Path folder;

    private String defaults() throws IOException {
        try (var in = getClass().getResourceAsStream("/config.yml")) {
            return new String(in.readAllBytes(), StandardCharsets.UTF_8);
        }
    }

    @Test void samplingSettings() throws IOException {
        Path file = folder.resolve("config.yml");
        Files.writeString(file, "spike-profiler: true\n");
        var migrated = CompanionConfig.load(file, defaults()).settings();
        assertTrue(migrated.spikeProfiler());
        assertEquals(new SpikeRecorder.Sampling(false, 30), migrated.sampling());
        Files.writeString(file, "spike-sampling-mode: hybrid\nspike-escalation-ms: 21\n");
        assertEquals(new SpikeRecorder.Sampling(true, 21), CompanionConfig.load(file, defaults()).settings().sampling());
        for (String bad : new String[]{"spike-sampling-mode: auto", "spike-escalation-ms: 2",
                "spike-escalation-ms: 51", "spike-escalation-ms: '30'"}) {
            Files.writeString(file, bad);
            assertThrows(IOException.class, () -> CompanionConfig.load(file, defaults()));
            assertEquals(bad, Files.readString(file));
        }
    }

    @Test void newAndCurrentFilesAreNotRewritten() throws IOException {
        Path file = folder.resolve("config.yml");
        var first = CompanionConfig.load(file, defaults());
        assertNull(first.backup());
        assertEquals(defaults(), Files.readString(file));
        assertEquals(1, first.settings().version());
        assertFalse(first.settings().pluginSockets());
        assertFalse(first.settings().spikeProfiler());
        assertTrue(first.settings().playerTraffic());
        assertEquals("127.0.0.1",first.settings().endpoint().getHost());
        var edited = defaults().replace("plugin-sockets: false","plugin-sockets: true # custom")
                .replace("spike-profiler: false","spike-profiler: true");
        Files.writeString(file,edited);
        var again = CompanionConfig.load(file,defaults());
        assertNull(again.backup());
        assertTrue(again.settings().pluginSockets());
        assertTrue(again.settings().spikeProfiler());
        assertEquals(edited, Files.readString(file));
    }

    @Test void migrateAndBackUpOnlyOnce() throws IOException {
        Path file = folder.resolve("config.yml");
        String old = "# Server settings\nlive-url: '' # keep files only\nplan-history: false\ncustom:\n  x: 3\n";
        Files.writeString(file, old);
        var result = CompanionConfig.load(file,defaults());
        assertEquals(old,Files.readString(result.backup()));
        assertNull(result.settings().endpoint());
        assertFalse(result.settings().planHistory());
        String updated = Files.readString(file);
        for (var key : new String[]{"# Server settings","# keep files only","x: 3","config-version: 1","player-traffic: true","plugin-sockets: false","Optional JVM"})
            assertTrue(updated.contains(key), updated);
        assertNull(CompanionConfig.load(file,defaults()).backup());
        assertEquals(updated,Files.readString(file));
    }

    @Test void missingKeysAndFutureUpgrade() throws IOException {
        Path file = folder.resolve("config.yml");
        Files.writeString(file,"config-version: 1\nlive-url: wss://example.org/api/health/push\nexclude-lan-ping: false\n");
        var result = CompanionConfig.load(file,defaults());
        assertNotNull(result.backup());
        assertFalse(result.settings().excludeLan());
        assertEquals("example.org",result.settings().endpoint().getHost());
        String v2 = defaults().replace("config-version: 1","config-version: 2") + "\nnew-setting: true\n";
        var upgraded = CompanionConfig.load(file,v2);
        assertEquals(2,upgraded.settings().version());
        assertTrue(Files.readString(file).contains("new-setting: true"));
        assertNotEquals(result.backup(),upgraded.backup());
        assertNull(CompanionConfig.load(file,v2).backup());
    }

    @Test void badSettingsStayUntouched() throws IOException {
        Path file = folder.resolve("config.yml");
        for (var bad : new String[]{"config-version: 99","config-version: -1","config-version: '1'","[bad",
                "plugin-sockets: 'false'","plan-history:","auto-profile: true\nauto-profile: false",
                "live-url: ws://example.org/api/health/push","live-url: wss://user:secret@example.org/api/health/push"}) {
            Files.writeString(file,bad);
            var error = assertThrows(IOException.class,()->CompanionConfig.load(file,defaults()),bad);
            assertFalse(error.getMessage().contains("secret"));
            assertEquals(bad, Files.readString(file));
        }
        try (var files = Files.list(folder)) { assertEquals(1,files.count()); }
    }
}
