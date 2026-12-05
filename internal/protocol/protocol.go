package protocol

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	FrameHello  byte = 1 // Client -> Relay: open new session
	FrameResume byte = 2 // Client -> Relay: resume existing session
	FrameReady  byte = 3 // Relay -> Client: session ready + peerAckSeq
	FrameData   byte = 4 // Bidirectional: seq(8) + payload
	FrameAck    byte = 5 // Bidirectional: ackSeq(8)
	FramePing   byte = 6 // Bidirectional: heartbeat
	FramePong   byte = 7 // Bidirectional: heartbeat reply
	FrameClose  byte = 8 // Bidirectional: clean EOF / close
	FrameErr    byte = 9 // Relay -> Client: fatal error message
)

const maxFrameSize = 4 * 1024 * 1024 // 4 MiB safety cap

var (
	// Version is set at build time via -ldflags "-X keeplink/internal/protocol.Version=..."
	Version = "dev"

	ErrFrameTooLarge = errors.New("frame exceeds maximum size")
)

// NewSessionID generates a random 16-byte hex session identifier.
func NewSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// WriteFrame writes a length-prefixed binary frame: [type:1][len:4][payload:len].
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > maxFrameSize {
		return ErrFrameTooLarge
	}
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadFrame reads a single length-prefixed binary frame.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	typ := hdr[0]
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > maxFrameSize {
		return 0, nil, ErrFrameTooLarge
	}
	var payload []byte
	if n > 0 {
		payload = make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return typ, payload, nil
}

// EncodeHello builds HELLO payload: [tokenLen:2][token][sidLen:2][sid][targetLen:2][target].
func EncodeHello(token, sessionID, target string) []byte {
	return encodeStrings(token, sessionID, target)
}

// DecodeHello parses HELLO payload.
func DecodeHello(b []byte) (token, sessionID, target string, err error) {
	parts, err := decodeStrings(b, 3)
	if err != nil {
		return "", "", "", err
	}
	return parts[0], parts[1], parts[2], nil
}

// EncodeResume builds RESUME payload: [token][sessionID][ackSeq:8].
func EncodeResume(token, sessionID string, ackSeq uint64) []byte {
	prefix := encodeStrings(token, sessionID)
	out := make([]byte, len(prefix)+8)
	copy(out, prefix)
	binary.BigEndian.PutUint64(out[len(prefix):], ackSeq)
	return out
}

// DecodeResume parses RESUME payload.
func DecodeResume(b []byte) (token, sessionID string, ackSeq uint64, err error) {
	if len(b) < 8 {
		return "", "", 0, errors.New("short resume payload")
	}
	parts, consumed, err := decodeStringsPrefix(b, 2)
	if err != nil {
		return "", "", 0, err
	}
	if len(b)-consumed != 8 {
		return "", "", 0, errors.New("invalid resume payload length")
	}
	ackSeq = binary.BigEndian.Uint64(b[consumed:])
	return parts[0], parts[1], ackSeq, nil
}

// EncodeReady builds READY payload: [peerAckSeq:8].
func EncodeReady(peerAckSeq uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], peerAckSeq)
	return b[:]
}

// DecodeReady parses READY payload.
func DecodeReady(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, errors.New("invalid ready payload")
	}
	return binary.BigEndian.Uint64(b), nil
}

// EncodeData builds DATA payload: [seq:8][bytes...].
func EncodeData(seq uint64, data []byte) []byte {
	out := make([]byte, 8+len(data))
	binary.BigEndian.PutUint64(out[:8], seq)
	copy(out[8:], data)
	return out
}

// DecodeData parses DATA payload.
func DecodeData(b []byte) (uint64, []byte, error) {
	if len(b) < 8 {
		return 0, nil, errors.New("short data payload")
	}
	return binary.BigEndian.Uint64(b[:8]), b[8:], nil
}

// EncodeAck builds ACK payload: [ackSeq:8].
func EncodeAck(ackSeq uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], ackSeq)
	return b[:]
}

// DecodeAck parses ACK payload.
func DecodeAck(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, errors.New("invalid ack payload")
	}
	return binary.BigEndian.Uint64(b), nil
}

// TuneTCP sets low-latency & aggressive keepalive options on TCP sockets.
func TuneTCP(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(10 * time.Second)
	}
}

func encodeStrings(strs ...string) []byte {
	total := 0
	for _, s := range strs {
		total += 2 + len(s)
	}
	out := make([]byte, 0, total)
	var lenBuf [2]byte
	for _, s := range strs {
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(s)))
		out = append(out, lenBuf[:]...)
		out = append(out, s...)
	}
	return out
}

func decodeStrings(b []byte, count int) ([]string, error) {
	parts, consumed, err := decodeStringsPrefix(b, count)
	if err != nil {
		return nil, err
	}
	if consumed != len(b) {
		return nil, fmt.Errorf("trailing bytes in frame")
	}
	return parts, nil
}

func decodeStringsPrefix(b []byte, count int) ([]string, int, error) {
	parts := make([]string, 0, count)
	off := 0
	for i := 0; i < count; i++ {
		if off+2 > len(b) {
			return nil, 0, errors.New("truncated string length")
		}
		n := int(binary.BigEndian.Uint16(b[off : off+2]))
		off += 2
		if off+n > len(b) {
			return nil, 0, errors.New("truncated string body")
		}
		parts = append(parts, string(b[off:off+n]))
		off += n
	}
	return parts, off, nil
}
