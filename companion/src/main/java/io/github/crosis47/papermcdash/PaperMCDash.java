package io.github.crosis47.papermcdash;

import com.google.gson.Gson;
import org.bukkit.Server;
import org.bukkit.command.Command;
import org.bukkit.command.CommandSender;
import org.bukkit.command.ConsoleCommandSender;
import org.bukkit.entity.Player;
import org.bukkit.event.EventHandler;
import org.bukkit.event.Listener;
import org.bukkit.event.player.PlayerJoinEvent;
import org.bukkit.plugin.java.JavaPlugin;

import java.io.IOException;
import java.lang.management.ManagementFactory;
import java.nio.file.AccessDeniedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.util.ArrayDeque;
import java.util.List;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.logging.Level;

public final class PaperMCDash extends JavaPlugin implements Listener {
    private static final int GRACE_SECONDS = 30;
    private final ArrayDeque<Point> history = new ArrayDeque<>();
    private final Gson gson = new Gson();
    private final AtomicBoolean writing = new AtomicBoolean();
    private Path folder;
    private boolean waiting;
    private long emptySince;
    private volatile boolean writeFailed;
    private TickProfiler profiler;
    private boolean autoProfile;

    private record Point(long time, int online, Double ping, double tps, double mspt, long heap) {}
    private record Report(int schema, String minecraft, int capacity, long maxHeap, long uptime,
                          boolean restartReady, boolean pending, int remaining, List<Point> samples,
                          TickProfiler.Profile profile) {}

    @Override
    public void onEnable() {
        folder = getDataFolder().toPath();
        saveDefaultConfig();
        autoProfile = getConfig().getBoolean("auto-profile", true);
        profiler = new TickProfiler(getLogger());
        getServer().getPluginManager().registerEvents(this, this);
        getServer().getScheduler().runTaskTimer(this, this::tick, 20, 20);
    }

    @Override
    public void onDisable() {
        if (profiler != null) profiler.close();
    }

    // Paper's restart command can shut down without relaunching if the script is missing.
    private boolean restartReady() {
        String script = getServer().spigot().getSpigotConfig().getString("settings.restart-script", "");
        return !script.isBlank() && !script.startsWith(" ") && script.indexOf('\0') < 0
                && Files.isRegularFile(Path.of(script.split(" ")[0]));
    }

    @Override
    public boolean onCommand(CommandSender sender, Command command, String label, String[] args) {
        if (command.getName().equalsIgnoreCase("dashprofile")) {
            if (!(sender instanceof ConsoleCommandSender) || args.length != 0) return false;
            sender.sendMessage(profiler.start(getServer().getPluginManager(), true)
                    ? "Sampling the main thread for 8 seconds. See Server health on the dashboard."
                    : "A profile is running or was started in the last minute.");
            return true;
        }
        if (!(sender instanceof ConsoleCommandSender) || args.length != 1) return false;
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

    @EventHandler
    public void onJoin(PlayerJoinEvent event) {
        emptySince = 0;
    }

    private void tick() {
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
        if (writing.get()) return;
        Runtime runtime = Runtime.getRuntime();
        var ping = players.stream().mapToInt(Player::getPing).average();
        history.addLast(new Point(System.currentTimeMillis(), players.size(),
                ping.isPresent() ? ping.getAsDouble() : null, Math.min(20, server.getTPS()[0]),
                server.getAverageTickTime(), runtime.totalMemory() - runtime.freeMemory()));
        while (history.size() > 120) history.removeFirst();
        Point point = history.getLast();
        var profile = profiler.observe(autoProfile && (point.tps() < 18 || point.mspt() >= 50), server.getPluginManager());
        Report report = new Report(1, server.getMinecraftVersion(), server.getMaxPlayers(),
                runtime.maxMemory(), ManagementFactory.getRuntimeMXBean().getUptime() / 1000,
                restartReady(), waiting, Math.max(0, remaining), List.copyOf(history), profile);
        writing.set(true);
        server.getScheduler().runTaskAsynchronously(this, () -> publish(report));
    }

    private void publish(Report report) {
        try {
            Files.createDirectories(folder);
            Path temp = Files.createFile(folder.resolve("health-" + java.util.UUID.randomUUID() + ".tmp"));
            try {
                Files.writeString(temp, gson.toJson(report));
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
        } finally {
            writing.set(false);
        }
    }
}
