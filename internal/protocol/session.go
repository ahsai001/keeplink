package protocol

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrSessionClosed = errors.New("session closed")
)

// SessionBridge binds a long-lived local TCP connection (ERP/DB Client or SQL Server)
// to a detachable, resumable tunnel connection.
type SessionBridge struct {
	ID        string
	localConn net.Conn
	outBuf    *RingBuffer

	mu           sync.Mutex
	tunnel       net.Conn
	tunnelWrite  sync.Mutex
	tunnelGen    uint64
	recvSeq      uint64
	peerAckSeq   uint64
	closed       atomic.Bool
	closeOnce    sync.Once
	doneCh       chan struct{}
	lastActivity atomic.Int64 // unix nano
	onStatus     func(connected bool)
}

// NewSessionBridge creates a bridge around localConn with the specified replay buffer size.
func NewSessionBridge(id string, localConn net.Conn, bufSize int, onStatus func(bool)) *SessionBridge {
	TuneTCP(localConn)
	sb := &SessionBridge{
		ID:        id,
		localConn: localConn,
		outBuf:    NewRingBuffer(bufSize),
		doneCh:    make(chan struct{}),
		onStatus:  onStatus,
	}
	sb.touch()
	go sb.readLocalLoop()
	return sb
}

func (s *SessionBridge) touch() {
	s.lastActivity.Store(time.Now().UnixNano())
}

// LastActivity returns the last time data or heartbeat flowed through the session.
func (s *SessionBridge) LastActivity() time.Time {
	return time.Unix(0, s.lastActivity.Load())
}

// RecvSeq returns the total bytes received from the remote peer and written to localConn.
func (s *SessionBridge) RecvSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recvSeq
}

// IsClosed reports whether the local connection / session has permanently ended.
func (s *SessionBridge) IsClosed() bool {
	return s.closed.Load()
}

// Done returns a channel that is closed when the session terminates permanently.
func (s *SessionBridge) Done() <-chan struct{} {
	return s.doneCh
}

// HasTunnel reports whether a tunnel is currently attached.
func (s *SessionBridge) HasTunnel() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tunnel != nil
}

// Close permanently terminates the session and closes both localConn and any active tunnel.
func (s *SessionBridge) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.mu.Lock()
		t := s.tunnel
		s.tunnel = nil
		s.mu.Unlock()
		if t != nil {
			_ = t.Close()
		}
		_ = s.localConn.Close()
		if s.onStatus != nil {
			s.onStatus(false)
		}
		close(s.doneCh)
	})
}

// AttachTunnel attaches a new tunnel connection, replays unacknowledged bytes
// from peerAckSeq, and blocks until the tunnel detaches or the session closes.
func (s *SessionBridge) AttachTunnel(t net.Conn, peerAckSeq uint64, heartbeatInterval time.Duration) error {
	if s.closed.Load() {
		_ = t.Close()
		return ErrSessionClosed
	}

	TuneTCP(t)

	// Replay any unacknowledged bytes before advertising this tunnel as active.
	replay, _, err := s.outBuf.ReplayFrom(peerAckSeq)
	if err != nil {
		_ = t.Close()
		return err
	}

	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		_ = t.Close()
		return ErrSessionClosed
	}
	old := s.tunnel
	s.tunnel = t
	s.tunnelGen++
	gen := s.tunnelGen
	if peerAckSeq > s.peerAckSeq {
		s.peerAckSeq = peerAckSeq
	}
	s.mu.Unlock()
	s.outBuf.Ack(peerAckSeq)

	if old != nil && old != t {
		_ = old.Close()
	}

	if len(replay) > 0 {
		if err := s.writeToTunnel(t, FrameData, EncodeData(peerAckSeq, replay)); err != nil {
			s.detachTunnel(gen, t)
			return err
		}
	}

	s.touch()
	if s.onStatus != nil {
		s.onStatus(true)
	}

	stopHB := make(chan struct{})
	if heartbeatInterval > 0 {
		go s.heartbeatLoop(gen, t, heartbeatInterval, stopHB)
	}

	err = s.readTunnelLoop(gen, t)
	close(stopHB)
	s.detachTunnel(gen, t)
	return err
}

func (s *SessionBridge) detachTunnel(gen uint64, t net.Conn) {
	s.mu.Lock()
	changed := s.tunnelGen == gen && s.tunnel == t
	if changed {
		s.tunnel = nil
	}
	s.mu.Unlock()
	_ = t.Close()
	if changed && s.onStatus != nil && !s.closed.Load() {
		s.onStatus(false)
	}
}

func (s *SessionBridge) writeToTunnel(t net.Conn, typ byte, payload []byte) error {
	s.tunnelWrite.Lock()
	defer s.tunnelWrite.Unlock()
	_ = t.SetWriteDeadline(time.Now().Add(15 * time.Second))
	err := WriteFrame(t, typ, payload)
	_ = t.SetWriteDeadline(time.Time{})
	return err
}

func (s *SessionBridge) currentTunnel() (uint64, net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tunnelGen, s.tunnel
}

func (s *SessionBridge) heartbeatLoop(gen uint64, t net.Conn, interval time.Duration, stopCh <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-s.doneCh:
			return
		case <-ticker.C:
			curGen, curT := s.currentTunnel()
			if curGen != gen || curT != t {
				return
			}
			if err := s.writeToTunnel(t, FramePing, nil); err != nil {
				s.detachTunnel(gen, t)
				return
			}
		}
	}
}

func (s *SessionBridge) readLocalLoop() {
	defer s.Close()
	buf := make([]byte, 32*1024)
	for {
		n, err := s.localConn.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			seq := s.outBuf.Write(chunk)
			s.touch()

			gen, t := s.currentTunnel()
			if t != nil {
				if werr := s.writeToTunnel(t, FrameData, EncodeData(seq, chunk)); werr != nil {
					s.detachTunnel(gen, t)
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				_, t := s.currentTunnel()
				if t != nil {
					_ = s.writeToTunnel(t, FrameClose, nil)
				}
			}
			return
		}
	}
}

func (s *SessionBridge) readTunnelLoop(gen uint64, t net.Conn) error {
	for {
		_ = t.SetReadDeadline(time.Now().Add(35 * time.Second))
		typ, payload, err := ReadFrame(t)
		if err != nil {
			return err
		}
		s.touch()

		switch typ {
		case FrameData:
			seq, data, err := DecodeData(payload)
			if err != nil {
				return err
			}
			s.mu.Lock()
			expected := s.recvSeq
			s.mu.Unlock()

			endSeq := seq + uint64(len(data))
			if endSeq <= expected {
				// Duplicate replay; ack current recvSeq and continue
				_ = s.writeToTunnel(t, FrameAck, EncodeAck(expected))
				continue
			}
			if seq < expected {
				data = data[expected-seq:]
			} else if seq > expected {
				return errors.New("stream gap detected")
			}

			if _, err := s.localConn.Write(data); err != nil {
				_ = s.writeToTunnel(t, FrameClose, nil)
				s.Close()
				return err
			}

			s.mu.Lock()
			s.recvSeq += uint64(len(data))
			newRecv := s.recvSeq
			s.mu.Unlock()

			if err := s.writeToTunnel(t, FrameAck, EncodeAck(newRecv)); err != nil {
				return err
			}

		case FrameAck:
			ack, err := DecodeAck(payload)
			if err != nil {
				return err
			}
			s.mu.Lock()
			if ack > s.peerAckSeq {
				s.peerAckSeq = ack
			}
			s.mu.Unlock()
			s.outBuf.Ack(ack)

		case FramePing:
			if err := s.writeToTunnel(t, FramePong, nil); err != nil {
				return err
			}

		case FramePong:
			// alive

		case FrameClose:
			s.Close()
			return nil

		case FrameErr:
			s.Close()
			return errors.New(string(payload))
		}
	}
}
