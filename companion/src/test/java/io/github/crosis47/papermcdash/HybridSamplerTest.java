package io.github.crosis47.papermcdash;

import java.lang.management.ManagementFactory;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;
import java.util.Queue;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.FutureTask;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.logging.Logger;
import org.bukkit.plugin.Plugin;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfSystemProperty;
import org.junit.jupiter.api.io.TempDir;
import static org.junit.jupiter.api.Assertions.*;

class HybridSamplerTest {
    @TempDir Path folder;

    @Test void thresholds() {
        var mode = new SpikeRecorder.Sampling(true, 30);
        assertTrue(mode.lightweight(29_999_999, Thread.State.RUNNABLE));
        assertFalse(mode.lightweight(30_000_000, Thread.State.RUNNABLE));
        assertFalse(mode.lightweight(51_000_000, Thread.State.RUNNABLE));
        for (var state : List.of(Thread.State.BLOCKED, Thread.State.WAITING, Thread.State.TIMED_WAITING))
            assertFalse(mode.lightweight(5_000_000, state));
        assertFalse(new SpikeRecorder.Sampling(false, 30).lightweight(5_000_000, Thread.State.RUNNABLE));
    }

    // Set synthetic tick ages to exercise real cross-thread captures without timer sleeps.
    private static void age(SpikeRecorder recorder, long tick, int ms) throws Exception {
        var field = SpikeRecorder.class.getDeclaredField("active");
        field.setAccessible(true);
        field.set(recorder, new SpikeRecorder.Mark(tick, System.currentTimeMillis()-ms,
                System.nanoTime()-ms*1_000_000L, 0));
    }

    @SuppressWarnings("unchecked")
    private static Queue<SpikeRecorder.Hit> events(SpikeRecorder recorder) throws Exception {
        var field = SpikeRecorder.class.getDeclaredField("events");
        field.setAccessible(true);
        return (Queue<SpikeRecorder.Hit>) field.get(recorder);
    }

    @Test void blockedThreadEscalatesAndOwnerIsCapturedOncePerTick() throws Exception {
        Thread main = Thread.currentThread();
        Object lock = new Object();
        var recorder = new SpikeRecorder(folder, new Plugin[0], Logger.getAnonymousLogger());
        recorder.sampling(new SpikeRecorder.Sampling(true, 50));
        var ready = new CountDownLatch(1);
        var task = new FutureTask<Void>(() -> {
            synchronized (lock) {
                ready.countDown();
                long deadline = System.nanoTime()+TimeUnit.SECONDS.toNanos(3);
                while (main.getState() != Thread.State.BLOCKED && System.nanoTime() < deadline) Thread.onSpinWait();
                assertEquals(Thread.State.BLOCKED, main.getState());
                for (int i=1; i<=2; i++) {
                    age(recorder, i, 5);
                    recorder.sample();
                    recorder.sample();
                }
            }
            return null;
        });
        Thread owner = Thread.ofPlatform().start(task);
        assertTrue(ready.await(3, TimeUnit.SECONDS));
        synchronized (lock) { /* hold main in BLOCKED while the owner samples it */ }
        task.get();
        var hits = events(recorder);
        assertEquals(6, hits.size());
        for (long tick=1; tick<=2; tick++) {
            var first = hits.remove();
            assertEquals(tick, first.tick());
            assertEquals(owner.threadId(), first.path().owner());
            assertEquals("LockOwnerSample", hits.remove().path().event());
            assertEquals("BLOCKED", hits.remove().path().state());
        }
    }

    @Test void boundedArchivePreservesBothPhases() {
        var hits = new ArrayList<SpikeRecorder.Hit>();
        var onset = new SpikeRecorder.PathSample("main","RUNNABLE","wall","",List.of("early"),null,true);
        hits.add(new SpikeRecorder.Hit(1005,1005,1,onset,1));
        for (int i=0; i<12; i++) {
            var path = new SpikeRecorder.PathSample("main","RUNNABLE","wall","",List.of("late"+i),null);
            for (int j=0; j<2; j++) hits.add(new SpikeRecorder.Hit(1030+i,1030+i,1,path,2));
        }
        var end = new SpikeRecorder.End(new SpikeRecorder.Mark(1,1000,0,0),1100,100,50.0);
        var traces = SpikeRecorder.correlate(end,hits,false,new TickMetrics(),null).traces();
        assertEquals(8, traces.size());
        assertEquals(onset, traces.getFirst().path());
        assertFalse(traces.get(1).path().lockInfoUnavailable());
    }

    private static void busy(int depth, AtomicBoolean done, CountDownLatch ready) {
        if (depth > 0) busy(depth-1, done, ready);
        else {
            ready.countDown();
            while (!done.get()) Thread.onSpinWait();
        }
    }

    @Test void runnableSampleIsBoundedAndEscalates() throws Exception {
        var recorder = new SpikeRecorder(folder, new Plugin[0], Logger.getAnonymousLogger());
        recorder.sampling(new SpikeRecorder.Sampling(true, 30));
        var done = new AtomicBoolean();
        var ready = new CountDownLatch(1);
        var task = new FutureTask<Void>(() -> {
            try {
                ready.await();
                var queue = events(recorder);
                recorder.sample();
                assertTrue(queue.isEmpty());
                for (int age : List.of(5, 35, 60, 5)) {
                    age(recorder, age, age);
                    recorder.sample();
                    var hit = queue.remove();
                    assertEquals(age, hit.tick());
                    assertEquals(48, hit.path().frames().size());
                    assertEquals(age < 30, hit.path().lockInfoUnavailable());
                }
                return null;
            } finally { done.set(true); }
        });
        Thread.ofPlatform().start(task);
        busy(64,done,ready);
        task.get();
    }

    @Test
    @EnabledIfSystemProperty(named="probe", matches="hybrid|detailed")
    void measureRunnable() throws Exception {
        boolean hybrid = System.getProperty("probe").equals("hybrid");
        var recorder = new SpikeRecorder(folder, new Plugin[0], Logger.getAnonymousLogger());
        recorder.sampling(new SpikeRecorder.Sampling(hybrid, 30));
        var bean = (com.sun.management.ThreadMXBean) ManagementFactory.getThreadMXBean();
        var done = new AtomicBoolean();
        var ready = new CountDownLatch(1);
        var task = new FutureTask<Void>(() -> {
            try {
                ready.await();
                var queue = events(recorder);
                for (int round=0; round<4; round++) {
                    long cpu = bean.getCurrentThreadCpuTime(), bytes = bean.getCurrentThreadAllocatedBytes();
                    int light = 0;
                    for (int i=0; i<10000; i++) {
                        age(recorder,i+1,5);
                        recorder.sample();
                        var path = queue.remove().path();
                        assertEquals(48, path.frames().size());
                        if (path.lockInfoUnavailable()) light++;
                    }
                    System.out.printf("probe hybrid=%b round=%d samplerCPUus=%.2f bytes=%d light=%d%n",
                            hybrid,round,(bean.getCurrentThreadCpuTime()-cpu)/1e7,
                            (bean.getCurrentThreadAllocatedBytes()-bytes)/10000,light);
                }
                return null;
            } finally { done.set(true); }
        });
        Thread.ofPlatform().start(task);
        busy(64,done,ready);
        task.get();
    }
}
