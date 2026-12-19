package io.github.crosis47.papermcdash;

import io.netty.buffer.ByteBuf;
import io.netty.buffer.Unpooled;
import io.netty.channel.*;
import io.netty.channel.embedded.EmbeddedChannel;
import org.junit.jupiter.api.Test;
import static org.junit.jupiter.api.Assertions.*;

class PlayerTrafficTest {
    record CustomPayloadPacket(Payload payload) {}
    record Payload(Type type) {}
    record Type(String id) {}
    record LevelChunkPacket() {}

    @Test void framesPassUnchangedAndCountersResetIndependently() {
        var channel = new EmbeddedChannel();
        var packet = new CustomPayloadPacket(new Payload(new Type("lss:client_info")));
        var pipeline = channel.pipeline();
        pipeline.addLast("splitter", new ChannelInboundHandlerAdapter());
        pipeline.addLast("decoder", new ChannelInboundHandlerAdapter() {
            @Override public void channelRead(ChannelHandlerContext ctx, Object msg) {
                ((ByteBuf)msg).release();
                ctx.fireChannelRead(packet);
            }
        });
        pipeline.addLast("prepender", new ChannelOutboundHandlerAdapter());
        pipeline.addLast("encoder", new ChannelOutboundHandlerAdapter() {
            @Override public void write(ChannelHandlerContext ctx, Object msg, ChannelPromise promise) {
                ctx.write(Unpooled.buffer().writeZero(150), promise);
            }
        });
        var meter = new PlayerTraffic(channel,"Java protocol");
        try {
            meter.install();
            channel.writeInbound(Unpooled.buffer().writeZero(60));
            assertSame(packet,channel.readInbound());
            channel.writeOutbound(new LevelChunkPacket());
            ByteBuf sent = channel.readOutbound();
            assertEquals(150,sent.readableBytes());
            sent.release();
            long now = System.nanoTime()+1_000_000_000L;
            meter.sample(now);
            assertEquals(60,meter.usage().received());
            assertEquals(150,meter.usage().sent());
            assertArrayEquals(new long[]{0,150},meter.usage().groups().get("Chunks"));
            assertArrayEquals(new long[]{60,0,60,0},meter.usage().channels().get("lss:client_info"));
            meter.sample(now+1_000_000_000L);
            assertTrue(meter.usage().groups().isEmpty());
            assertArrayEquals(new long[]{0,0,60,0},meter.usage().channels().get("lss:client_info"));
            meter.close();
            channel.runPendingTasks();
            assertFalse(pipeline.names().stream().anyMatch(name -> name.startsWith("papermcdash-")));
        } finally {
            channel.finishAndReleaseAll();
        }
    }
}
