package io.github.crosis47.papermcdash;

import java.io.IOException;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.WebSocket;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.time.Duration;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CompletionStage;

// Outbound only. A shared secret grants write-only access to health telemetry.
final class LiveConnection implements AutoCloseable {
    private final Path folder;
    private final URI endpoint;
    private HttpClient client;
    private String key;
    private CompletableFuture<WebSocket> connecting, sending;
    private WebSocket socket;
    private long retryAt, sentAt;
    private volatile boolean watching;

    boolean watching() { return watching; }

    LiveConnection(Path folder, URI endpoint) {
        this.folder = folder;
        this.endpoint = endpoint;
    }

    static URI endpoint(String url) throws IOException {
        if (url.isBlank()) return null;
        try {
            URI uri = URI.create(url);
            if (uri.getHost() != null && uri.getUserInfo() == null && uri.getFragment() == null &&
                    uri.getPort() <= 65535 && uri.getPort() != 0 && "/api/health/push".equals(uri.getPath())) {
                boolean local = Set.of("localhost", "127.0.0.1", "[::1]").contains(uri.getHost());
                if ("wss".equals(uri.getScheme()) || local && "ws".equals(uri.getScheme())) return uri;
            }
        } catch (IllegalArgumentException ignored) {
            // Avoid echoing the configured URL in command replies and logs.
        }
        throw new IOException("Invalid live-url. Use wss or loopback ws ending in /api/health/push, or '' for files only.");
    }

    boolean ready(long now) {
        if (endpoint == null) return false;
        try {
            if (socket != null) {
                if (socket.isInputClosed() || socket.isOutputClosed() || sending != null &&
                        (sending.isCompletedExceptionally() || !sending.isDone() && now - sentAt > 3000)) {
                    socket.abort();
                    watching = false;
                    socket = null;
                    sending = null;
                } else return true;
            }
            if (connecting != null) {
                if (!connecting.isDone()) return false;
                socket = connecting.join();
                connecting = null;
                return true;
            }
            if (now < retryAt) return false;
            retryAt = now + 15000;
            if (key == null) {
                String secret = UUID.randomUUID().toString() + UUID.randomUUID();
                Files.createDirectories(folder);
                Path temp = Files.createTempFile(folder, "live-", ".tmp");
                try {
                    Files.writeString(temp, secret);
                    Files.move(temp, folder.resolve("live.key"), StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE);
                    key = secret;
                } finally {
                    Files.deleteIfExists(temp);
                }
            }
            if (client == null) client = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(4)).build();
            connecting = client.newWebSocketBuilder().connectTimeout(Duration.ofSeconds(5))
                    .header("X-PaperMCDash-Key", key).buildAsync(endpoint, new WebSocket.Listener() {
                        @Override
                        public CompletionStage<?> onText(WebSocket ws, CharSequence text, boolean last) {
                            watching = last && "live".contentEquals(text);
                            ws.request(1);
                            return null;
                        }
                    });
        } catch (IOException | RuntimeException failed) {
            connecting = null;
        }
        return false;
    }

    void send(String data, long now) {
        if (sending != null && !sending.isDone()) return;
        sentAt = now;
        sending = socket.sendText(data, true);
    }

    @Override
    public void close() {
        if (connecting != null) {
            connecting.thenAccept(WebSocket::abort);
            connecting.cancel(true);
        }
        if (socket != null) socket.abort();
        if (client != null) client.shutdownNow();
    }
}
