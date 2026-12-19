package io.github.crosis47.papermcdash;

import java.net.InetSocketAddress;
import java.util.UUID;
import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.*;

class PlayerLatencyTest {
    @Test void javaAndBedrockZeroHaveDifferentMeanings() {
        var local = new InetSocketAddress("127.0.0.1",19132);
        var java = new PlayerLatency().read(UUID.randomUUID(),0,local,false);
        assertEquals(new PlayerLatency.Reading(0,"paper",null),java);
        assertEquals("lan",PlayerLatency.classify(false,0,local,true).excluded());
        for (int value : new int[]{-1,0}) {
            assertEquals("unavailable",PlayerLatency.classify(true,value,local,false).excluded());
        }
        assertEquals("lan",PlayerLatency.classify(true,40,local,true).excluded());
        assertEquals("unknown",PlayerLatency.classify(true,40,null,true).excluded());
        assertEquals(new PlayerLatency.Reading(48,"geyser",null),
                PlayerLatency.classify(true,48,new InetSocketAddress("203.0.113.1",19132),true));
    }
}
