package io.github.crosis47.papermcdash;

import jdk.jfr.Event;
import jdk.jfr.Name;
import jdk.jfr.StackTrace;
import jdk.jfr.consumer.RecordedClass;
import jdk.jfr.consumer.RecordingStream;

import java.util.*;
import java.util.regex.Pattern;

/** Only plugin labels and the type of evidence leave this classifier. */
final class SqlAttribution {
    private static final String SHARED = "";
    private static final String MARKER = "papermcdash.PluginLoader";
    private static final Pattern POOL = Pattern.compile(
            "(?i)(?:^|[ ._:-])(?:hikari(?:cp|pool)?|pool|housekeeper|connection[ -](?:adder|closer))(?:[ ._:#-]|$)");
    private final Map<String, Class<?>> plugins = new LinkedHashMap<>();
    private final Map<String, String> packages = new HashMap<>();
    private final Map<Long, String> loaders = new HashMap<>();

    @Name(MARKER)
    @StackTrace(false)
    static final class LoaderMarker extends Event {
        Class<?> mainClass;
        String plugin;
    }

    void register(String plugin, Class<?> main) {
        plugins.put(plugin, main);
        String path = main.getPackageName();
        if (path.contains(".")) packages.merge(path, plugin, SqlAttribution::combine);
    }

    // Paper class loaders need not be named. Let JFR provide the exact loader ID
    // for each main class in the same recording as the socket stack frames.
    void listen(RecordingStream stream) {
        loaders.clear();
        stream.enable(LoaderMarker.class).withoutStackTrace();
        stream.onEvent(MARKER, e -> {
            RecordedClass main = e.getClass("mainClass");
            String name = e.getString("plugin");
            Class<?> expected = plugins.get(name);
            if (expected != null && main != null && expected.getName().equals(main.getName()) && main.getClassLoader() != null) {
                identify(main.getClassLoader().getId(), name);
            }
        });
    }

    void markLoaders() {
        plugins.forEach((name, main) -> {
            var event = new LoaderMarker();
            event.mainClass = main;
            event.plugin = name;
            event.commit();
        });
    }

    void identify(long id, String name) {
        loaders.merge(id, name, SqlAttribution::combine);
    }

    private static String combine(String a, String b) {
        if (a == null) return b;
        if (b == null || a.equals(b)) return a;
        return SHARED;
    }

    String packageOwner(String type) {
        for (int i = type.lastIndexOf('.'); i > 0; i = type.lastIndexOf('.', i-1)) {
            String owner = packages.get(type.substring(0,i));
            if (owner != null) return owner;
        }
        return null;
    }

    static boolean driver(String type) {
        return type.startsWith("org.mariadb.jdbc.") || type.startsWith("com.mysql.") ||
                type.contains(".org.mariadb.jdbc.") || type.contains(".com.mysql.cj.") || type.contains(".com.mysql.jdbc.");
    }

    private String workerOwner(String thread) {
        if (thread == null || thread.isBlank()) return null;
        int offset = thread.startsWith("[") ? 1 : 0;
        String owner = null;
        for (String name : plugins.keySet()) {
            int end = offset + name.length();
            if (name.length() < 3 || !thread.regionMatches(true,offset,name,0,name.length())) continue;
            if (offset == 1 ? end < thread.length() && thread.charAt(end) == ']'
                    : end == thread.length() || " -_.:#/".indexOf(thread.charAt(end)) >= 0) {
                owner = combine(owner,name);
            }
        }
        return owner;
    }

    record Match(String plugin, String evidence) {}

    final class Candidates {
        private String code, loader;

        void frame(String type, long loaderId) {
            // A shared JDBC driver may be supplied by a different plugin.
            if (driver(type)) return;
            String byLoader = loaders.get(loaderId);
            if (byLoader != null && !byLoader.isEmpty()) loader = combine(loader,byLoader);
            String byPackage = packageOwner(type);
            if (byPackage != null && !byPackage.isEmpty()) code = combine(code,byPackage);
        }

        Match resolve(String thread) {
            String named = workerOwner(thread);
            String owner = combine(combine(code,loader),named);
            if (owner == null) return new Match("Unattributed","unknown");
            if (owner.isEmpty()) return new Match("Unattributed","conflict");
            if (code != null) return new Match(owner,"package");
            if (loader != null) return new Match(owner,"loader");
            return new Match(owner,POOL.matcher(thread).find() ? "pool" : "worker");
        }
    }
}
