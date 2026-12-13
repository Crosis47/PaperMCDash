package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

const (
	rconMaxInput     = 1400 // Fits Minecraft's 1460-byte request buffer with framing.
	rconMaxPacket    = 64 << 10
	rconMaxReply     = 64 << 10
	rconResponse     = 0
	rconExecute      = 2
	rconAuthResponse = 2
	rconAuthenticate = 3
)

type rconPacket struct {
	id, kind int32
	text     string
}

func validRCONInput(value string) bool {
	return len(value) > 0 && len(value) <= rconMaxInput && !strings.ContainsAny(value, "\x00\r\n")
}

func runRCON(ctx context.Context, address, password, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return "", errors.New("Could not connect to Paper RCON")
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return "", errors.New("Could not initialize the RCON connection")
	}
	if err := writeRCONPacket(conn, rconPacket{1, rconAuthenticate, password}); err != nil {
		return "", errors.New("Could not send the RCON authentication request")
	}
	auth, err := readRCONPacket(conn)
	if err == nil && auth.id == 1 && auth.kind == rconResponse && auth.text == "" {
		auth, err = readRCONPacket(conn)
	}
	if err != nil || auth.kind != rconAuthResponse {
		return "", errors.New("Did not receive an RCON authentication response")
	}
	if auth.id != 1 {
		return "", errors.New("Paper rejected the RCON password")
	}

	uncertain := errors.New("Could not read the complete RCON reply. Check the server before retrying")
	if err := writeRCONPacket(conn, rconPacket{2, rconExecute, command}); err != nil {
		return "", uncertain
	}
	packet, err := readRCONPacket(conn)
	if err != nil || packet.kind != rconResponse || packet.id != 2 {
		return "", uncertain
	}
	// Minecraft replies to an unknown packet type with the given ID. This marks
	// the end of the previous reply, including when it spans several packets.
	if err := writeRCONPacket(conn, rconPacket{3, rconResponse, ""}); err != nil {
		return "", uncertain
	}
	var output strings.Builder
	for {
		remaining := rconMaxReply - output.Len()
		if len(packet.text) > remaining {
			output.WriteString(packet.text[:remaining])
			return output.String() + "\n[Reply truncated]", nil
		}
		output.WriteString(packet.text)
		packet, err = readRCONPacket(conn)
		if err != nil || packet.kind != rconResponse {
			return "", uncertain
		}
		if packet.id == 3 {
			return output.String(), nil
		}
		if packet.id != 2 {
			return "", uncertain
		}
	}
}

func writeRCONPacket(w io.Writer, packet rconPacket) error {
	data := make([]byte, 14+len(packet.text))
	binary.LittleEndian.PutUint32(data[0:4], uint32(len(data)-4))
	binary.LittleEndian.PutUint32(data[4:8], uint32(packet.id))
	binary.LittleEndian.PutUint32(data[8:12], uint32(packet.kind))
	copy(data[12:], packet.text)
	_, err := w.Write(data)
	return err
}

func readRCONPacket(r io.Reader) (rconPacket, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return rconPacket{}, err
	}
	size := binary.LittleEndian.Uint32(header[:])
	if size < 10 || size > rconMaxPacket {
		return rconPacket{}, errors.New("invalid RCON packet length")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return rconPacket{}, err
	}
	if data[size-2] != 0 || data[size-1] != 0 {
		return rconPacket{}, errors.New("invalid RCON packet terminator")
	}
	return rconPacket{
		id:   int32(binary.LittleEndian.Uint32(data[0:4])),
		kind: int32(binary.LittleEndian.Uint32(data[4:8])),
		text: string(data[8 : size-2]),
	}, nil
}
