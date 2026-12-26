package io.github.crosis47.papermcdash;

import java.io.IOException;
import java.lang.reflect.Proxy;
import java.util.List;
import java.util.concurrent.atomic.AtomicInteger;
import org.junit.jupiter.api.Test;
import oshi.hardware.NetworkIF;

import static org.junit.jupiter.api.Assertions.*;

class BandwidthPortableTest {
    @Test void cachesRefreshesAndRediscoversAfterFailureOrEmptySet() throws Exception {
        var discoveries = new AtomicInteger();
        var updates = new AtomicInteger();
        var nic = (NetworkIF) Proxy.newProxyInstance(NetworkIF.class.getClassLoader(),
                new Class<?>[]{NetworkIF.class}, (proxy, method, args) -> switch (method.getName()) {
                    case "getName" -> "adapter";
                    case "getIndex" -> 3;
                    case "updateAttributes" -> updates.incrementAndGet() != 32;
                    case "getBytesRecv" -> 10L * updates.get();
                    case "getBytesSent" -> 20L * updates.get();
                    default -> throw new AssertionError(method);
                });
        var source = new Bandwidth.Portable(() ->
                discoveries.incrementAndGet() == 3 ? List.of() : List.of(nic));
        for (int i = 1; i <= 30; i++) {
            assertEquals(new Bandwidth.Bytes(10L * i, 20L * i, 3), source.read().get("adapter"));
            assertEquals(1, discoveries.get());
        }
        source.read();
        assertEquals(2, discoveries.get());
        assertThrows(IOException.class, source::read);
        assertTrue(source.read().isEmpty());
        assertEquals(3, discoveries.get());
        assertEquals(new Bandwidth.Bytes(330, 660, 3), source.read().get("adapter"));
        assertEquals(4, discoveries.get());
    }
}
