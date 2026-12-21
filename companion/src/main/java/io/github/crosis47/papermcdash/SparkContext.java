package io.github.crosis47.papermcdash;

import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.*;
import java.util.concurrent.ConcurrentMap;
import java.util.concurrent.atomic.LongAdder;

/** Optional read-only link to Paper's bundled spark. No commands, uploads or sampler lifecycle calls. */
final class SparkContext {
    record MethodShare(String method, double percent) {}
    record Window(long start, long end, String engine, boolean partial, List<MethodShare> methods) {}
    record Snapshot(long observed, Double tps10s, Double meanMs10s, Double maxMs10s, Window background) {}

    private static final String API = "me.lucko.spark.api.";
    private static final String COMMON = "me.lucko.spark.paper.common.";
    private final String mainThread = Thread.currentThread().getName();
    private final Map<Long, Snapshot> batch = new HashMap<>();
    private long lastRead;

    // Run on the telemetry worker. Cache per batch, including failures during startup.
    Snapshot read(long tickEnd, long now) {
        if (now != lastRead) {
            lastRead = now;
            batch.clear();
        }
        try {
            Object spark = Class.forName(API+"SparkProvider").getMethod("get").invoke(null);
            long window = Long.MIN_VALUE;
            try {
                Class<?> timing = Class.forName(COMMON+"sampler.window.ProfilingWindowUtils");
                if (timing.getField("WINDOW_SIZE_MILLIS").getInt(null) == 60000)
                    window = timing.getField("WINDOW_ADJUSTMENT_MILLIS").getInt(null);
            } catch (ReflectiveOperationException | RuntimeException | LinkageError ignored) {}
            long key = window == Long.MIN_VALUE ? 0 : Math.floorDiv(tickEnd + window, 60000);
            if (batch.containsKey(key)) return batch.get(key);
            Double tps = null, mean = null, max = null;
            try {
                tps = finite(poll(spark,"tps","DoubleStatistic","TicksPerSecond"));
                var info = poll(spark,"mspt","GenericStatistic","MillisPerTick");
                var type = Class.forName(API+"statistic.misc.DoubleAverageInfo");
                mean = finite(type.getMethod("mean").invoke(info));
                max = finite(type.getMethod("max").invoke(info));
            } catch (ReflectiveOperationException | RuntimeException | LinkageError ignored) {}
            Window profile = null;
            try {
                if (window != Long.MIN_VALUE && spark.getClass().getName().equals(COMMON+"api.SparkApi"))
                    profile = background(spark,(int)key,key*60000-window,tickEnd,now);
            } catch (ReflectiveOperationException | RuntimeException | LinkageError ignored) {
                // Unsupported internal layout: retain public API metrics only.
            }
            Snapshot result = tps == null && mean == null && profile == null ? null : new Snapshot(now,tps,mean,max,profile);
            batch.put(key,result);
            return result;
        } catch (ReflectiveOperationException | RuntimeException | LinkageError unavailable) {
            return null;
        }
    }

    private static Double finite(Object value) {
        return value instanceof Double n && Double.isFinite(n) && n >= 0 ? n : null;
    }

    private static Object poll(Object spark, String method, String stat, String window) throws ReflectiveOperationException {
        Object source = Class.forName(API+"Spark").getMethod(method).invoke(spark);
        Object seconds = Class.forName(API+"statistic.StatisticWindow$"+window).getField("SECONDS_10").get(null);
        return Class.forName(API+"statistic.types."+stat).getMethod("poll",Enum.class).invoke(source,seconds);
    }

    private static Field field(Class<?> type,String name) throws ReflectiveOperationException {
        Field f = type.getDeclaredField(name);
        if (!f.trySetAccessible()) throw new IllegalAccessException();
        return f;
    }

    // The public API has no call tree. Never exportData()/toProto(): exports can
    // relabel nodes or collect private server configuration. Read concurrent counters only.
    private Window background(Object spark,int window,long start,long end,long now) throws ReflectiveOperationException {
        Object platform = field(spark.getClass(),"platform").get(spark);
        Object container = platform.getClass().getMethod("getSamplerContainer").invoke(platform);
        Method active = container.getClass().getMethod("getActiveSampler");
        Object sampler = active.invoke(container);
        if (sampler == null) return null;
        Class<?> type = sampler.getClass();
        String engine = type.getName();
        if (!engine.equals(COMMON+"sampler.java.JavaSampler") && !engine.equals(COMMON+"sampler.async.AsyncSampler")) return null;
        if (!Boolean.TRUE.equals(type.getMethod("isRunningInBackground").invoke(sampler)) ||
                !"EXECUTION".equals(String.valueOf(type.getMethod("getMode").invoke(sampler)))) return null;
        long since = (long) type.getMethod("getStartTime").invoke(sampler);
        if (since > end) return null;
        Object aggregator = field(type,"dataAggregator").get(sampler);
        Class<?> base = Class.forName(COMMON+"sampler.aggregator.AbstractDataAggregator");
        if (!(field(base,"threadData").get(aggregator) instanceof ConcurrentMap<?,?> roots)) return null;
        Object root = roots.get(mainThread);
        if (root == null) return null;
        var node = Class.forName(COMMON+"sampler.node.AbstractNode");
        var stack = Class.forName(COMMON+"sampler.node.StackTraceNode");
        var times = field(node,"times");
        long total = weight(times, root, window);
        if (total <= 0) return null;
        var children = node.getMethod("getChildren");
        var className = stack.getMethod("getClassName");
        var method = stack.getMethod("getMethodName");
        var queue = new ArrayDeque<Object>();
        queue.add(root);
        var weights = new HashMap<String,Long>();
        int remaining = 12000;
        while (!queue.isEmpty() && remaining > 0) {
            Object parent = queue.remove();
            long self = weight(times,parent,window);
            for (Object child : (Collection<?>) children.invoke(parent)) {
                if (--remaining <= 0) break;
                long inclusive = weight(times,child,window);
                if (inclusive <= 0) continue;
                self -= inclusive;
                queue.add(child);
            }
            if (remaining > 0 && self > 0 && parent != root) {
                String label = className.invoke(parent)+"."+method.invoke(parent);
                if (label.length() <= 160) weights.merge(label,self,Long::sum);
            }
        }
        if (active.invoke(container) != sampler) return null;
        var top = weights.entrySet().stream().sorted(Map.Entry.<String,Long>comparingByValue().reversed()).limit(5)
                .map(e -> new MethodShare(e.getKey(), Math.min(100,100.0*e.getValue()/total))).toList();
        return new Window(Math.max(since,start),Math.min(now,start+60000),type.getSimpleName(),remaining<=0,top);
    }

    private static long weight(Field times,Object node,int key) throws IllegalAccessException {
        if (times.get(node) instanceof ConcurrentMap<?,?> map && map.get(key) instanceof LongAdder sum) return sum.sum();
        return 0;
    }
}
