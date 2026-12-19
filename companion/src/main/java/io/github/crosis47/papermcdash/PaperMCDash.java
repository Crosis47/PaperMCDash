package io.github.crosis47.papermcdash;

import com.google.gson.Gson;
import com.destroystokyo.paper.event.server.ServerTickEndEvent;
import org.bukkit.Server;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.command.ConsoleCommandSender;
import org.bukkit.command.RemoteConsoleCommandSender;
import org.bukkit.entity.Player;
import org.bukkit.event.EventHandler;
import org.bukkit.event.Listener;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.event.player.PlayerQuitEvent;
import org.bukkit.plugin.java.JavaPlugin;

import java.io.IOException;
import java.lang.management.ManagementFactory;
import java.nio.file.AccessDeniedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.List;
import java.net.Inet6Address;
import java.net.InetAddress;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.TimeUnit;
import java.util.logging.Level;

public final class PaperMCDash extends JavaPlugin implements Listener {
    private static final int GRACE_SECONDS = 30;
    private final ArrayDeque<Point> history = new ArrayDeque<>();
    private final Gson gson = new Gson();
    private final TickMetrics metrics = new TickMetrics();
    private final Bandwidth bandwidth = new Bandwidth();
    private Bandwidth.Rate network;
    private final java.util.Map<String, PlayerTraffic> traffic = new java.util.concurrent.ConcurrentHashMap<>();
    private boolean monitorPlayers;
    private final PluginTraffic plugins = new PluginTraffic();
    private PluginTraffic.Snapshot pluginSnapshot;
    private final ScheduledExecutorService worker = Executors.newSingleThreadScheduledExecutor(
            Thread.ofPlatform().daemon().name("PaperMCDash telemetry").factory());
    private LiveConnection live;
    private volatile Snapshot snapshot;
    private volatile Audience audience;
    private boolean excludeLan;
    private final PlayerLatency latency = new PlayerLatency();
    private int halfSeconds;
    private long lastSequence, lastFile, lastHistory;
    private Path folder;
    private boolean waiting;
    private long emptySince;
    private volatile boolean writeFailed;
    private TickProfiler profiler;
    private PlanHistory plan;
    private boolean autoProfile;

    private record Point(long time, int online, Double ping, double tps, double mspt, long heap, Bandwidth.Rate network) {}
    private record PlayerPing(String name, int ping, String pingSource, String excluded, PlayerTraffic.Usage traffic) {}
    private record Audience(List<PlayerPing> roster, long pingSum, int measured) {}
    private record Snapshot(String minecraft, int capacity, double[] tps, double mspt, String script,
                            boolean pending, int remaining, TickProfiler.Profile profile) {}
    private record Report(int schema, String minecraft, int capacity, long maxHeap, long uptime,
                          boolean restartReady, boolean pending, int remaining, List<Point> samples,
                          TickProfiler.Profile profile, TickMetrics.Stats stats, PlanHistory.Sample plan,
                          List<PlayerPing> players, PluginTraffic.Snapshot pluginTraffic) {}

    @Override
    public void onEnable() {
        folder = getDataFolder().toPath();
        saveDefaultConfig();
        monitorPlayers = getConfig().getBoolean("player-traffic", true);
        getServer().getOnlinePlayers().forEach(this::track);
        autoProfile = getConfig().getBoolean("auto-profile", true);
        excludeLan = getConfig().getBoolean("exclude-lan-ping", true);
        live = new LiveConnection(folder, getConfig().getString("live-url", "ws://127.0.0.1:8080/api/health/push"), getLogger());
        profiler = new TickProfiler(getLogger());
        if (getConfig().getBoolean("plan-history", true) && getServer().getPluginManager().isPluginEnabled("Plan")) {
            plan = new PlanHistory(getLogger());
        }
        getServer().getPluginManager().registerEvents(this, this);
        getServer().getScheduler().runTask(this, () -> {
            plugins.discover(getServer());
            if (getConfig().getBoolean("plugin-sockets", false)) worker.execute(() -> plugins.start(getLogger()));
        });
        getServer().getScheduler().runTaskTimer(this, this::tick, 10, 10);
        worker.scheduleWithFixedDelay(this::sample, 250, 250, TimeUnit.MILLISECONDS);
    }

    @Override
    public void onDisable() {
        traffic.values().forEach(PlayerTraffic::close);
        traffic.clear();
        worker.execute(plugins::close);
        if (plan != null) plan.close();
        if (profiler != null) profiler.close();
        if (live != null) worker.execute(live::close);
        worker.shutdown();
    }

    // Paper's restart command can shut down without relaunching if the script is missing.
    private boolean restartReady() {
        return restartReady(getServer().spigot().getSpigotConfig().getString("settings.restart-script", ""));
    }

    private static boolean restartReady(String script) {
        return !script.isBlank() && !script.startsWith(" ") && script.indexOf('\0') < 0
                && Files.isRegularFile(Path.of(script.split(" ")[0]));
    }

    @Override
    public boolean onCommand(CommandSender sender, Command command, String label, String[] args) {
        if (!(sender instanceof ConsoleCommandSender || sender instanceof RemoteConsoleCommandSender)) return false;
        if (command.getName().equalsIgnoreCase("dashprofile")) {
            if (args.length > 1 || (args.length == 1 && !args[0].equals("30"))) return false;
            int seconds = args.length == 1 ? 30 : 8;
            sender.sendMessage(profiler.start(getServer().getPluginManager(), true, seconds)
                    ? "Sampling the main thread for " + seconds + " seconds. See Server health on the dashboard."
                    : "A profile is running or was started in the last minute.");
            return true;
        }
        if (args.length != 1) return false;
        switch (args[0]) {
            case "wait" -> {
                if (!restartReady()) {
                    sender.sendMessage("Check settings.restart-script in spigot.yml before scheduling.");
                    return true;
                }
                waiting = true;
                sender.sendMessage("PaperMCDash will restart Paper after 30 empty seconds.");
            }
            case "cancel" -> {
                waiting = false;
                sender.sendMessage("PaperMCDash restart cancelled.");
            }
            default -> { return false; }
        }
        emptySince = 0;
        return true;
    }

    private void track(Player player) {
        if (!monitorPlayers) return;
        var reading = latency.read(player.getUniqueId(), player.getPing(), player.getAddress(), false);
        var meter = PlayerTraffic.attach(player, getLogger(), reading.source().equals("paper") ? "Java protocol" : "Bedrock");
        if (meter != null) traffic.put(player.getName(), meter);
    }

    @EventHandler
    public void onJoin(PlayerJoinEvent event) {
        track(event.getPlayer());
        emptySince = 0;
        if (!event.getPlayer().hasPlayedBefore()) {
            getLogger().info("First join: " + event.getPlayer().getName());
        }
        updatePlayers(null);
    }

    @EventHandler
    public void onQuit(PlayerQuitEvent event) {
        var meter = traffic.remove(event.getPlayer().getName());
        if (meter != null) meter.close();
        updatePlayers(event.getPlayer());
    }

    @EventHandler
    public void onTickEnd(ServerTickEndEvent event) {
        metrics.record(event.getTickDuration());
    }

    static boolean local(InetAddress address) {
        return address.isLoopbackAddress() || address.isSiteLocalAddress() || address.isLinkLocalAddress()
                || address instanceof Inet6Address && (address.getAddress()[0] & 0xfe) == 0xfc;
    }

    private void updatePlayers(Player leaving) {
        var online = getServer().getOnlinePlayers();
        var players = new ArrayList<PlayerPing>(online.size());
        int measured = 0;
        long sum = 0;
        for (Player player : online) {
            if (player == leaving) continue;
            var reading = latency.read(player.getUniqueId(), player.getPing(), player.getAddress(), excludeLan);
            players.add(new PlayerPing(player.getName(), reading.ms(), reading.source(), reading.excluded(), null));
            if (reading.excluded() != null) continue;
            sum += reading.ms();
            measured++;
        }
        audience = new Audience(players, sum, measured);
    }

    private void tick() {
        if (++halfSeconds % 2 != 0) {
            if (live.watching()) updatePlayers(null);
            return;
        }
        updatePlayers(null);
        Server server = getServer();
        var players = server.getOnlinePlayers();
        long now = System.nanoTime();
        if (!players.isEmpty()) emptySince = 0;
        else if (waiting && emptySince == 0) emptySince = now;
        int remaining = emptySince == 0 ? GRACE_SECONDS : GRACE_SECONDS - (int) ((now - emptySince) / 1_000_000_000L);
        if (waiting && remaining <= 0) {
            waiting = false;
            emptySince = 0;
            if (restartReady() && server.getOnlinePlayers().isEmpty()) {
                getLogger().info("Server empty for 30 seconds. Requesting Paper restart.");
                server.spigot().restart();
                return;
            }
            getLogger().warning("Restart cancelled. Check the restart script.");
        }
        double[] tps = server.getTPS();
        double mspt = server.getAverageTickTime();
        var profile = profiler.observe(autoProfile && (tps[0] < 18 || mspt >= 50), server.getPluginManager());
        snapshot = new Snapshot(server.getMinecraftVersion(), server.getMaxPlayers(), tps, mspt,
                server.spigot().getSpigotConfig().getString("settings.restart-script", ""),
                waiting, Math.max(0, remaining), profile);
    }

    private void sample() {
        try {
            Snapshot state = snapshot;
            Audience players = audience;
            long seq = metrics.sequence();
            if (state == null || players == null || seq == lastSequence) return;
            long wall = System.currentTimeMillis();
            long now = System.nanoTime();
            boolean connected = live.ready(wall);
            boolean historyDue = wall - lastHistory >= 950;
            if (!historyDue && (!connected || !live.watching())) return;
            lastSequence = seq;
            Runtime runtime = Runtime.getRuntime();
            if (historyDue) {
                network = bandwidth.sample();
                traffic.values().forEach(meter -> meter.sample(now));
                pluginSnapshot = plugins.sample(now, traffic.values());
            }
            var roster = players.roster.stream().map(player -> {
                var meter = traffic.get(player.name);
                return meter == null ? player : new PlayerPing(player.name, player.ping, player.pingSource, player.excluded, meter.usage());
            }).toList();
            var point = new Point(wall, roster.size(), players.measured == 0 ? null : (double)players.pingSum / players.measured,
                    Math.min(20, state.tps[0]), state.mspt, runtime.totalMemory() - runtime.freeMemory(), network);
            if (historyDue) {
                lastHistory = wall;
                history.addLast(point);
                while (history.size() > 120) history.removeFirst();
            }
            boolean fileDue = historyDue && (!connected || wall - lastFile >= 4900);
            var stats = metrics.snapshot(seq, wall, now, state.tps[1], state.tps[2], players.measured, excludeLan, fileDue);
            long uptime = ManagementFactory.getRuntimeMXBean().getUptime() / 1000;
            boolean ready = restartReady(state.script);
            var context = plan == null ? null : plan.latest;
            if (connected) {
                live.send(encode(new Report(1, state.minecraft, state.capacity, runtime.maxMemory(), uptime,
                        ready, state.pending, state.remaining, List.of(point), state.profile, stats, context, roster, pluginSnapshot)), wall);
            }
            if (fileDue) {
                publish(new Report(1, state.minecraft, state.capacity, runtime.maxMemory(), uptime,
                        ready, state.pending, state.remaining, List.copyOf(history), state.profile, stats, context, roster, pluginSnapshot));
                lastFile = wall;
            }
        } catch (RuntimeException error) {
            if (!writeFailed) getLogger().log(Level.WARNING, "Could not update telemetry", error);
            writeFailed = true;
        }
    }

    // Keep the existing 512 KiB health feed usable on unusually large servers.
    private String encode(Report report) {
        String json = gson.toJson(report);
        if (json.length() <= 170_000 || json.getBytes(java.nio.charset.StandardCharsets.UTF_8).length <= 512 * 1024) return json;
        var basic = report.players.stream().map(p -> new PlayerPing(p.name, p.ping, p.pingSource, p.excluded, null)).toList();
        return gson.toJson(new Report(report.schema, report.minecraft, report.capacity, report.maxHeap, report.uptime,
                report.restartReady, report.pending, report.remaining, report.samples, report.profile, report.stats,
                report.plan, basic, null));
    }

    private void publish(Report report) {
        try {
            Files.createDirectories(folder);
            Path temp = Files.createFile(folder.resolve("health-" + java.util.UUID.randomUUID() + ".tmp"));
            try {
                Files.writeString(temp, encode(report));
                // A Windows reader may briefly hold the destination without FILE_SHARE_DELETE.
                for (int retry = 0; ; retry++) {
                    try {
                        Files.move(temp, folder.resolve("health.json"), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING);
                        break;
                    } catch (AccessDeniedException locked) {
                        if (retry >= 4) throw locked;
                        Thread.sleep(25L << retry);
                    }
                }
            } finally {
                Files.deleteIfExists(temp);
            }
            writeFailed = false;
        } catch (InterruptedException interrupted) {
            Thread.currentThread().interrupt();
        } catch (IOException | RuntimeException error) {
            if (!writeFailed) getLogger().log(Level.WARNING, "Could not publish dashboard health", error);
            writeFailed = true;
        }
    }
}
