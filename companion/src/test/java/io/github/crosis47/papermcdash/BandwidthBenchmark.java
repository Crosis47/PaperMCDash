package io.github.crosis47.papermcdash;

import com.sun.management.ThreadMXBean;
import java.lang.management.ManagementFactory;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.HashMap;
import java.util.Map;
import java.util.function.Supplier;
import oshi.SystemInfo;

// Standalone microbenchmark. Keep the original discovery path as a control.
public final class BandwidthBenchmark {
    private static final ThreadMXBean CPU = (ThreadMXBean) ManagementFactory.getThreadMXBean();
    private static volatile Object sink;

    public static void main(String[] args) throws Exception {
        var hardware = new SystemInfo().getHardware();
        var cached = hardware.getNetworkIFs(false);
        System.out.println("Interfaces: " + cached.size());
        if (cached.isEmpty()) throw new IllegalStateException("No usable interfaces");
        var baseline = new Bandwidth();
        run("original", () -> {
            var counters = new HashMap<String, Bandwidth.Bytes>();
            for (var nic : hardware.getNetworkIFs(false))
                counters.put(nic.getName(), new Bandwidth.Bytes(nic.getBytesRecv(), nic.getBytesSent()));
            return baseline.observe(counters, System.nanoTime());
        });
        run("cached update only", () -> {
            for (var nic : cached)
                if (!nic.updateAttributes()) throw new IllegalStateException("Refresh failed");
            return cached;
        });
        run("companion", new Bandwidth()::sample);
        verify();
    }

    private static void verify() throws Exception {
        boolean linux = "Linux".equalsIgnoreCase(System.getProperty("os.name"));
        Bandwidth.Source source = linux ? new BandwidthLinux() : new Bandwidth.Portable();
        for (int i = 0; i < 20; i++) {
            var before = reference(linux);
            var actual = source.read();
            var after = reference(linux);
            if (!actual.keySet().equals(before.keySet()) || !actual.keySet().equals(after.keySet()))
                throw new AssertionError("Different interface selection");
            actual.forEach((name, value) -> {
                var low = before.get(name);
                var high = after.get(name);
                if (value.received() < low.received() || value.received() > high.received()
                        || value.sent() < low.sent() || value.sent() > high.sent())
                    throw new AssertionError("Counters outside reference range for " + name);
            });
        }
        System.out.println("20 snapshots matched OSHI selection and counter bounds"
                + (linux ? " including sysfs" : ""));
    }

    private static Map<String, Bandwidth.Bytes> reference(boolean linux) throws Exception {
        var result = new HashMap<String, Bandwidth.Bytes>();
        for (var nic : new SystemInfo().getHardware().getNetworkIFs(false)) {
            long rx = nic.getBytesRecv(), tx = nic.getBytesSent();
            if (linux) {
                var stats = Path.of("/sys/class/net", nic.getName(), "statistics");
                long sysRx = Long.parseLong(Files.readString(stats.resolve("rx_bytes")).trim());
                long sysTx = Long.parseLong(Files.readString(stats.resolve("tx_bytes")).trim());
                if (sysRx < rx || sysTx < tx || !nic.updateAttributes()
                        || sysRx > nic.getBytesRecv() || sysTx > nic.getBytesSent())
                    throw new AssertionError("OSHI and sysfs disagree");
                rx = sysRx;
                tx = sysTx;
            }
            result.put(nic.getName(), new Bandwidth.Bytes(rx, tx));
        }
        return result;
    }

    private static long used() throws InterruptedException {
        System.gc();
        Thread.sleep(150);
        return ManagementFactory.getMemoryMXBean().getHeapMemoryUsage().getUsed();
    }

    private static void run(String label, Supplier<?> sample) throws Exception {
        for (int i = 0; i < 500; i++) sink = sample.get();
        long heap = used();
        long allocated = CPU.getCurrentThreadAllocatedBytes();
        long cpu = CPU.getCurrentThreadCpuTime();
        long start = System.nanoTime();
        int n = 3000, valid = 0;
        for (int i = 0; i < n; i++) if ((sink = sample.get()) != null) valid++;
        long elapsed = System.nanoTime() - start;
        cpu = CPU.getCurrentThreadCpuTime() - cpu;
        allocated = CPU.getCurrentThreadAllocatedBytes() - allocated;
        long retained = used() - heap;
        System.out.printf("%s: %d/%d usable, %.1f B/sample, %.2f us/sample, %.2f CPU us/sample, %+d B heap after GC%n",
                label, valid, n, (double) allocated / n, elapsed / 1e3 / n, cpu / 1e3 / n, retained);
        if (valid == 0) throw new IllegalStateException("No results");
    }
}
