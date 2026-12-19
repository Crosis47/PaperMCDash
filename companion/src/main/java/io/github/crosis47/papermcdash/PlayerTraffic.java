package io.github.crosis47.papermcdash;

import io.netty.buffer.ByteBuf;
import io.netty.channel.*;
import org.bukkit.entity.Player;

import java.util.*;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.atomic.AtomicLongArray;
import java.util.logging.Logger;

/** A passive observer of one Paper play connection. Never retain buffers or packet contents. */
final class PlayerTraffic {
    record Usage(String edition, long received, long sent, long intervalMs, Map<String, long[]> groups,
                 Map<String, long[]> channels) {}
    private static final String[] GROUPS = {"Chunks", "Entities", "Blocks", "Chat & commands",
            "Inventory", "Plugin messages", "Movement", "Other packets"};
    private static final String PREFIX = "papermcdash-";
    private static final List<String> HANDLERS = List.of("in-frame", "out-frame", "in-type", "out-type");
    private final AtomicLongArray counts = new AtomicLongArray(GROUPS.length * 2);
    private final Map<String, AtomicLongArray> channels = new ConcurrentHashMap<>();
    private final Map<String, long[]> channelTotals = new HashMap<>();
    private final String edition;
    private final Channel channel;
    private volatile boolean active;
    private volatile boolean closed;
    private volatile Usage usage;
    // Only the channel event loop accesses these fields.
    private int incoming, outgoing = 7;
    private String outgoingChannel;
    // Only the telemetry worker samples the counters.
    private long last = System.nanoTime(), received, sent;

    PlayerTraffic(Channel channel, String edition) {
        this.channel = channel;
        this.edition = edition;
    }

    static PlayerTraffic attach(Player player, Logger log, String edition) {
        try {
            Object handle = player.getClass().getMethod("getHandle").invoke(player);
            Object listener = handle.getClass().getField("connection").get(handle);
            Object connection = listener.getClass().getField("connection").get(listener);
            Channel channel = (Channel) connection.getClass().getField("channel").get(connection);
            var meter = new PlayerTraffic(channel, edition);
            channel.eventLoop().execute(() -> {
                try {
                    if (!meter.closed && channel.isOpen()) meter.install();
                } catch (RuntimeException | LinkageError e) {
                    meter.close();
                    log.warning("Connection counters unavailable on this pipeline (" + e.getClass().getSimpleName() + ")");
                }
            });
            return meter;
        } catch (ReflectiveOperationException | RuntimeException | LinkageError e) {
            log.warning("Player traffic unavailable on this server (" + e.getClass().getSimpleName() + ")");
            return null;
        }
    }

    // Observe compressed frame lengths inside the length prefix. Decode/encode
    // boundaries supply the packet type without reading or modifying payload bytes.
    void install() {
        var pipeline = channel.pipeline();
        pipeline.addAfter("splitter", PREFIX + "in-frame", new ChannelInboundHandlerAdapter() {
            @Override public void channelRead(ChannelHandlerContext ctx, Object msg) {
                int prior = incoming;
                incoming = msg instanceof ByteBuf buf ? buf.readableBytes() : 0;
                try { ctx.fireChannelRead(msg); } finally { incoming = prior; }
            }
        });
        pipeline.addAfter("decoder", PREFIX + "in-type", new ChannelInboundHandlerAdapter() {
            @Override public void channelRead(ChannelHandlerContext ctx, Object msg) {
                if (incoming > 0) {
                    int group = group(msg);
                    count(group, 0, incoming, group == 5 ? channelName(msg) : null);
                    incoming = 0;
                }
                ctx.fireChannelRead(msg);
            }
        });
        pipeline.addAfter("encoder", PREFIX + "out-type", new ChannelOutboundHandlerAdapter() {
            @Override public void write(ChannelHandlerContext ctx, Object msg, ChannelPromise promise) {
                int prior = outgoing;
                String priorName = outgoingChannel;
                outgoing = group(msg);
                outgoingChannel = outgoing == 5 ? channelName(msg) : null;
                try { ctx.write(msg, promise); } finally { outgoing = prior; outgoingChannel = priorName; }
            }
        });
        pipeline.addAfter("prepender", PREFIX + "out-frame", new ChannelOutboundHandlerAdapter() {
            @Override public void write(ChannelHandlerContext ctx, Object msg, ChannelPromise promise) {
                if (msg instanceof ByteBuf buf) count(outgoing, 1, buf.readableBytes(), outgoingChannel);
                ctx.write(msg, promise);
            }
        });
        active = true;
    }

    private static final ClassValue<Integer> TYPES = new ClassValue<>() {
        @Override protected Integer computeValue(Class<?> type) {
            String name = type.getName().substring(type.getPackageName().length() + 1);
            if (name.contains("CustomPayload")) return 5;
            if (name.contains("Chunk") || name.contains("LightUpdate")) return 0;
            if (name.contains("Block") || name.contains("SectionBlocks")) return 2;
            if (name.contains("Chat") || name.contains("Command") || name.contains("Message")) return 3;
            if (name.contains("Container") || name.contains("Inventory") || name.contains("Slot")
                    || name.contains("CarriedItem") || name.contains("Recipe")) return 4;
            if (name.contains("MovePlayer") || name.contains("PlayerPosition") || name.contains("PlayerInput")
                    || name.contains("MoveVehicle")) return 6;
            if (name.contains("Entit") || name.contains("Mob") || name.contains("Equipment")
                    || name.contains("Passengers") || name.contains("PlayerInfo") || name.contains("RotateHead")) return 1;
            return 7;
        }
    };

    private static int group(Object packet) { return TYPES.get(packet.getClass()); }

    private static String channelName(Object packet) {
        try {
            Object payload = packet.getClass().getMethod("payload").invoke(packet);
            Object type = payload.getClass().getMethod("type").invoke(payload);
            String id = type.getClass().getMethod("id").invoke(type).toString();
            if (id.length() <= 96) return id;
        } catch (ReflectiveOperationException | RuntimeException | LinkageError ignored) {}
        return "Unknown channel";
    }

    private void count(int group, int direction, int bytes, String name) {
        counts.addAndGet(group * 2 + direction, bytes);
        if (name != null) {
            if (channels.size() >= 24 && !channels.containsKey(name)) name = "Other channels";
            channels.computeIfAbsent(name, k -> new AtomicLongArray(2)).addAndGet(direction, bytes);
        }
    }

    void sample(long now) {
        if (!active || closed || now <= last) return;
        var groups = new LinkedHashMap<String, long[]>();
        for (int i = 0; i < GROUPS.length; i++) {
            long rx = counts.getAndSet(i * 2, 0), tx = counts.getAndSet(i * 2 + 1, 0);
            received += rx;
            sent += tx;
            if (rx + tx > 0) groups.put(GROUPS[i], new long[]{rx, tx});
        }
        var names = new TreeMap<String, long[]>();
        channels.forEach((name, bytes) -> {
            long rx = bytes.getAndSet(0, 0), tx = bytes.getAndSet(1, 0);
            var total = channelTotals.computeIfAbsent(name, k -> new long[2]);
            total[0] += rx;
            total[1] += tx;
            names.put(name, new long[]{rx, tx, total[0], total[1]});
        });
        usage = new Usage(edition, received, sent, Math.max(1, (now - last) / 1_000_000L), groups, names);
        last = now;
    }

    Usage usage() { return usage; }

    void close() {
        closed = true;
        channel.eventLoop().execute(() -> {
            var pipeline = channel.pipeline();
            for (String key : HANDLERS) {
                if (pipeline.get(PREFIX + key) != null) pipeline.remove(PREFIX + key);
            }
        });
    }
}
