package io.github.crosis47.papermcdash;

import java.util.List;
import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.*;

class SpikeRecorderTest {
    @Test void sparkIsOptional() {
        assertNull(new SparkContext().read(1000,4000));
    }

    @Test void separateNeighborsAndCorrelateOnlyOverlappingEvents() {
        var metrics = new TickMetrics();
        for (double ms : new double[]{10,20,250,30,60}) metrics.record(ms);
        var tick = new SpikeRecorder.End(new SpikeRecorder.Mark(3,1000,0,0),1250,250,12.0);
        var blocked = new SpikeRecorder.PathSample("main","BLOCKED","wall","Plugin",List.of("Server.tick","Plugin.lock"),42L);
        var lock = new SpikeRecorder.PathSample("main","event","JavaMonitorEnter","Plugin",blocked.frames(),42L);
        var worker = new SpikeRecorder.PathSample("worker-42","RUNNABLE","ExecutionSample","Plugin",List.of("Plugin.work"),null);
        var spike = SpikeRecorder.correlate(tick,List.of(
                new SpikeRecorder.Hit(1000,1000,2,blocked,0),
                new SpikeRecorder.Hit(1050,1050,3,blocked,1),
                new SpikeRecorder.Hit(1060,1060,3,blocked,2),
                new SpikeRecorder.Hit(1100,1100,0,worker,0),
                new SpikeRecorder.Hit(900,1000,0,lock,0),
                new SpikeRecorder.Hit(1020,1200,0,lock,0),
                new SpikeRecorder.Hit(990,1010,0,null,0),
                new SpikeRecorder.Hit(1240,1300,0,null,0)),true,metrics,null);
        assertEquals(20,spike.gcMs());
        assertEquals(12,spike.cpuMs());
        assertEquals(3,spike.traces().size());
        assertEquals(2,spike.traces().get(0).hits());
        assertEquals(3,spike.traces().get(0).sampledCpuMs());
        assertEquals(1,spike.traces().get(1).hits());
        assertEquals(180,spike.traces().get(1).overlapMs());
        assertEquals(worker,spike.traces().get(2).path());
        assertEquals(new TickMetrics.Neighbors(2,15,20,0),spike.before());
        assertEquals(new TickMetrics.Neighbors(2,45,60,1),spike.after());
    }
}
