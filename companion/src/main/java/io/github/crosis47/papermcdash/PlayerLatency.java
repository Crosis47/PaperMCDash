package io.github.crosis47.papermcdash;

import java.lang.reflect.Method;
import java.net.InetSocketAddress;
import java.util.UUID;

/** Optional APIs are resolved once. No address leaves the server. */
final class PlayerLatency {
    record Reading(int ms, String source, String excluded) {}

    private final Method geyser = method("org.geysermc.geyser.api.GeyserApi", "api");
    private final Method connection = method("org.geysermc.geyser.api.GeyserApi", "connectionByUuid", UUID.class);
    private final Method ping = method("org.geysermc.geyser.api.connection.GeyserConnection", "ping");
    private final Method floodgate = method("org.geysermc.floodgate.api.FloodgateApi", "getInstance");
    private final Method floodgatePlayer = method("org.geysermc.floodgate.api.FloodgateApi", "isFloodgatePlayer", UUID.class);

    private static Method method(String type, String name, Class<?>... args) {
        try {
            return Class.forName(type, false, PlayerLatency.class.getClassLoader()).getMethod(name, args);
        } catch (ReflectiveOperationException | RuntimeException | LinkageError unavailable) {
            return null;
        }
    }

    private static Object invoke(Method method, Object target, Object... args) {
        if (method == null) return null;
        try {
            return method.invoke(target, args);
        } catch (ReflectiveOperationException | RuntimeException | LinkageError unavailable) {
            return null;
        }
    }

    Reading read(UUID id, int paperPing, InetSocketAddress paperAddress, boolean excludeLan) {
        Object api = invoke(geyser, null);
        Object session = api == null ? null : invoke(connection, api, id);
        if (session != null) {
            Object latency = invoke(ping, session);
            // The upstream socket is implementation-specific. Fall back to Paper's
            // address for the LAN policy if Geyser doesn't expose one.
            Object upstream = null;
            if (excludeLan) {
                try {
                    upstream = session.getClass().getMethod("getSocketAddress").invoke(session);
                } catch (ReflectiveOperationException | RuntimeException | LinkageError unavailable) {}
            }
            return classify(true, latency instanceof Integer ms ? ms : 0,
                    upstream instanceof InetSocketAddress address ? address : paperAddress, excludeLan);
        }
        Object fg = invoke(floodgate, null);
        boolean bedrock = fg != null && Boolean.TRUE.equals(invoke(floodgatePlayer, fg, id));
        return classify(bedrock, bedrock ? 0 : paperPing, paperAddress, excludeLan);
    }

    static Reading classify(boolean bedrock, int ms, InetSocketAddress address, boolean excludeLan) {
        if (bedrock && ms <= 0) return new Reading(0, "bedrock", "unavailable");
        String reason = null;
        if (excludeLan) {
            if (address == null || address.getAddress() == null) reason = "unknown";
            else if (PaperMCDash.local(address.getAddress())) reason = "lan";
        }
        return new Reading(ms, bedrock ? "geyser" : "paper", reason);
    }
}
