package io.github.crosis47.papermcdash;

import org.bukkit.configuration.InvalidConfigurationException;
import org.bukkit.configuration.file.YamlConfiguration;
import org.yaml.snakeyaml.LoaderOptions;
import org.yaml.snakeyaml.Yaml;
import org.yaml.snakeyaml.constructor.SafeConstructor;
import org.yaml.snakeyaml.error.MarkedYAMLException;
import org.yaml.snakeyaml.error.YAMLException;

import java.io.IOException;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.util.LinkedHashMap;
import java.util.Map;

record CompanionConfig(int version, boolean playerTraffic, boolean pluginSockets, boolean autoProfile, boolean spikeProfiler,
                       SpikeRecorder.Sampling sampling,
                       boolean planHistory, boolean excludeLan, URI endpoint) {
    record Loaded(CompanionConfig settings, Path backup) {}

    // Load strictly before changing either the live settings or the server's file.
    private static Map<?, ?> parse(String text) throws IOException {
        var options = new LoaderOptions();
        options.setAllowDuplicateKeys(false);
        try {
            Object data = new Yaml(new SafeConstructor(options)).load(text);
            if (data instanceof Map<?, ?> values) return values;
            if (data == null && text.lines().allMatch(s -> s.isBlank() || s.stripLeading().startsWith("#"))) return Map.of();
            throw new IOException("config.yml must contain a mapping of settings.");
        } catch (MarkedYAMLException e) {
            var mark = e.getProblemMark();
            throw new IOException("Invalid YAML or duplicate key in config.yml" +
                    (mark == null ? "." : " at line " + (mark.getLine() + 1) + "."));
        } catch (YAMLException e) {
            throw new IOException("Invalid YAML in config.yml.");
        }
    }

    static Loaded load(Path file, String defaults) throws IOException {
        var schema = parse(defaults);
        int current = (Integer) schema.get("config-version");
        if (Files.isSymbolicLink(file)) file = file.toRealPath();
        boolean fresh = Files.notExists(file);
        String original = fresh ? defaults : Files.readString(file);
        var existing = parse(original);
        Object revision = existing.containsKey("config-version") ? existing.get("config-version") : 0;
        if (!(revision instanceof Integer version) || version < 0) throw new IOException("Invalid config-version.");
        if (version > current) throw new IOException("Config version " + version + " requires a newer companion.");

        var merged = new LinkedHashMap<Object,Object>(existing);
        for (var entry : schema.entrySet()) {
            Object key = entry.getKey();
            if (!existing.containsKey(key)) merged.put(key, entry.getValue());
            if (!entry.getValue().getClass().isInstance(merged.get(key))) {
                throw new IOException("Invalid " + key + ". Expected " +
                        (entry.getValue() instanceof Boolean ? "true or false." : entry.getValue() instanceof Integer ? "an integer." : "a string."));
            }
        }
        merged.put("config-version", current);
        String mode = (String) merged.get("spike-sampling-mode");
        if (!mode.equals("detailed") && !mode.equals("hybrid"))
            throw new IOException("Expected detailed or hybrid for spike-sampling-mode.");
        int escalation = (int) merged.get("spike-escalation-ms");
        if (escalation < 3 || escalation > 50)
            throw new IOException("Expected spike-escalation-ms between 3 and 50.");
        var settings = new CompanionConfig(current, (boolean) merged.get("player-traffic"),
                (boolean) merged.get("plugin-sockets"), (boolean) merged.get("auto-profile"), Boolean.TRUE.equals(merged.get("spike-profiler")),
                new SpikeRecorder.Sampling(mode.equals("hybrid"), escalation),
                (boolean) merged.get("plan-history"), (boolean) merged.get("exclude-lan-ping"),
                LiveConnection.endpoint((String) merged.get("live-url")));
        if (!fresh && merged.equals(existing)) return new Loaded(settings, null);

        String output = defaults;
        if (!fresh) {
            var template = new YamlConfiguration();
            var config = new YamlConfiguration();
            try {
                template.loadFromString(defaults);
                config.loadFromString(original);
            } catch (InvalidConfigurationException e) {
                throw new IOException("Could not read config.yml for migration.");
            }
            for (String key : template.getKeys(false)) {
                if (!existing.containsKey(key)) {
                    config.set(key, template.get(key));
                    config.setComments(key, template.getComments(key));
                    config.setInlineComments(key, template.getInlineComments(key));
                }
            }
            config.set("config-version", current);
            output = config.saveToString();
            if (!merged.equals(parse(output))) throw new IOException("Migration would change existing values. Check config.yml.");
        }

        Files.createDirectories(file.getParent());
        Path temp = Files.createTempFile(file.getParent(), "config-", ".tmp");
        Path backup = null;
        try {
            Files.writeString(temp, output, StandardCharsets.UTF_8);
            if (!fresh) {
                if (!original.equals(Files.readString(file))) throw new IOException("config.yml changed during reload. Try again.");
                backup = Files.createTempFile(file.getParent(), "config.yml.v" + version + "-", ".bak");
                Files.copy(file, backup, StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.COPY_ATTRIBUTES);
            }
            Files.move(temp, file, StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
        } finally {
            Files.deleteIfExists(temp);
        }
        return new Loaded(settings, backup);
    }
}
