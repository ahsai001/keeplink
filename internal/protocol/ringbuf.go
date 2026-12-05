package protocol

import (
	"errors"
	"sync"
)

const (
	defaultMaxBufferCap = 16 * 1024 * 1024 // 16 MiB default max cap
	initialBufferCap    = 64 * 1024        // 64 KiB starting allocation per session
)

var (
	ErrAckOutOfRange = errors.New("ack offset is older than retained ring buffer")
)

// RingBuffer retains recently sent, unacknowledged bytes keyed by absolute stream
// offset so that on tunnel resume any unacknowledged bytes can be replayed cleanly.
// It starts small (initialBufferCap) and grows dynamically up to maxCapacity only
// when unacknowledged bytes accumulate, shrinking back once acknowledged.
type RingBuffer struct {
	mu          sync.Mutex
	buf         []byte
	initCap     uint64
	maxCapacity uint64
	baseSeq     uint64 // oldest retained byte offset
	nextSeq     uint64 // next byte offset to be written
}

// NewRingBuffer creates a dynamic circular replay buffer with the given maximum byte capacity.
func NewRingBuffer(maxCapacity int) *RingBuffer {
	if maxCapacity <= 0 {
		maxCapacity = defaultMaxBufferCap
	}
	initCap := initialBufferCap
	if maxCapacity < initCap {
		initCap = maxCapacity
	}
	return &RingBuffer{
		buf:         make([]byte, initCap),
		initCap:     uint64(initCap),
		maxCapacity: uint64(maxCapacity),
	}
}

// resize reallocates r.buf to newCap while preserving all retained bytes [r.baseSeq, r.nextSeq).
// Caller must hold r.mu.
func (r *RingBuffer) resize(newCap uint64) {
	oldCap := uint64(len(r.buf))
	if newCap == oldCap {
		return
	}
	newBuf := make([]byte, newCap)
	for s := r.baseSeq; s < r.nextSeq; s++ {
		newBuf[s%newCap] = r.buf[s%oldCap]
	}
	r.buf = newBuf
}

// Write appends p to the buffer and returns the starting sequence offset for p.
// The buffer grows dynamically up to maxCapacity as needed; if unacknowledged
// bytes exceed maxCapacity, the oldest bytes are overwritten.
func (r *RingBuffer) Write(p []byte) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	startSeq := r.nextSeq
	n := uint64(len(p))
	if n == 0 {
		return startSeq
	}

	needed := (r.nextSeq - r.baseSeq) + n
	curCap := uint64(len(r.buf))
	if needed > curCap && curCap < r.maxCapacity {
		newCap := curCap
		for newCap < needed && newCap < r.maxCapacity {
			newCap *= 2
		}
		if newCap > r.maxCapacity {
			newCap = r.maxCapacity
		}
		r.resize(newCap)
		curCap = newCap
	}

	if n >= curCap {
		tail := p[n-curCap:]
		r.nextSeq += n
		r.baseSeq = r.nextSeq - curCap
		off := r.baseSeq % curCap
		first := curCap - off
		copy(r.buf[off:], tail[:first])
		if first < curCap {
			copy(r.buf[:off], tail[first:])
		}
		return startSeq
	}

	off := r.nextSeq % curCap
	first := curCap - off
	if n <= first {
		copy(r.buf[off:], p)
	} else {
		copy(r.buf[off:], p[:first])
		copy(r.buf[0:], p[first:])
	}
	r.nextSeq += n
	if r.nextSeq-r.baseSeq > curCap {
		r.baseSeq = r.nextSeq - curCap
	}
	return startSeq
}

// Ack advances the acknowledged offset, allowing already-received bytes to be
// discarded and shrinking the buffer back to initCap once caught up.
func (r *RingBuffer) Ack(seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if seq > r.nextSeq {
		seq = r.nextSeq
	}
	if seq > r.baseSeq {
		r.baseSeq = seq
	}
	if uint64(len(r.buf)) > r.initCap && (r.nextSeq-r.baseSeq) <= r.initCap/2 {
		r.resize(r.initCap)
	}
}

// ReplayFrom returns a copy of all retained bytes starting at seq up to nextSeq.
// Returns ErrAckOutOfRange if seq < baseSeq or seq > nextSeq.
func (r *RingBuffer) ReplayFrom(seq uint64) ([]byte, uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if seq < r.baseSeq || seq > r.nextSeq {
		return nil, r.nextSeq, ErrAckOutOfRange
	}
	curCap := uint64(len(r.buf))
	count := int(r.nextSeq - seq)
	out := make([]byte, count)
	for i := 0; i < count; i++ {
		out[i] = r.buf[(seq+uint64(i))%curCap]
	}
	return out, r.nextSeq, nil
}

// NextSeq returns the current write cursor (total bytes written).
func (r *RingBuffer) NextSeq() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nextSeq
}

// Capacity returns the current allocated buffer capacity in bytes.
func (r *RingBuffer) Capacity() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.buf)
}
