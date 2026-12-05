package protocol

import (
	"bytes"
	"errors"
	"testing"
)

func TestDynamicRingBufferGrowthAndShrink(t *testing.T) {
	const maxCap = 1024 * 1024 // 1 MiB
	rb := NewRingBuffer(maxCap)

	if rb.Capacity() != initialBufferCap {
		t.Fatalf("expected initial capacity %d, got %d", initialBufferCap, rb.Capacity())
	}

	// Steady-state writes with Ack should NOT grow the buffer beyond initialBufferCap.
	chunk := bytes.Repeat([]byte("A"), 32*1024)
	for i := 0; i < 20; i++ {
		rb.Write(chunk)
		rb.Ack(rb.NextSeq())
	}
	if rb.Capacity() != initialBufferCap {
		t.Fatalf("expected steady-state capacity %d, got %d", initialBufferCap, rb.Capacity())
	}

	// Unacknowledged burst (300 KiB) should grow buffer dynamically and preserve all bytes.
	startSeq := rb.NextSeq()
	var expected []byte
	for i := 0; i < 10; i++ {
		b := bytes.Repeat([]byte{byte('0' + i)}, 30*1024)
		expected = append(expected, b...)
		rb.Write(b)
	}
	if rb.Capacity() <= initialBufferCap || rb.Capacity() > maxCap {
		t.Fatalf("expected grown capacity in (%d, %d], got %d", initialBufferCap, maxCap, rb.Capacity())
	}

	got, nextSeq, err := rb.ReplayFrom(startSeq)
	if err != nil {
		t.Fatalf("ReplayFrom failed: %v", err)
	}
	if nextSeq != startSeq+uint64(len(expected)) {
		t.Fatalf("unexpected nextSeq: got %d want %d", nextSeq, startSeq+uint64(len(expected)))
	}
	if !bytes.Equal(got, expected) {
		t.Fatalf("replayed bytes mismatch (got len=%d want len=%d)", len(got), len(expected))
	}

	// Once acknowledged, buffer shrinks back to initialBufferCap.
	rb.Ack(nextSeq)
	if rb.Capacity() != initialBufferCap {
		t.Fatalf("expected shrunk capacity %d after Ack, got %d", initialBufferCap, rb.Capacity())
	}
}

func TestDynamicRingBufferOverflowCap(t *testing.T) {
	const maxCap = 256 * 1024 // 256 KiB
	rb := NewRingBuffer(maxCap)

	// Write 512 KiB without Ack -> capped at 256 KiB, oldest overwritten.
	data := make([]byte, 512*1024)
	for i := range data {
		data[i] = byte(i)
	}
	rb.Write(data)

	if rb.Capacity() != maxCap {
		t.Fatalf("expected capacity capped at %d, got %d", maxCap, rb.Capacity())
	}

	if _, _, err := rb.ReplayFrom(0); !errors.Is(err, ErrAckOutOfRange) {
		t.Fatalf("expected ErrAckOutOfRange for overwritten offset 0, got %v", err)
	}

	tailStart := uint64(len(data) - maxCap)
	got, _, err := rb.ReplayFrom(tailStart)
	if err != nil {
		t.Fatalf("ReplayFrom tailStart failed: %v", err)
	}
	if !bytes.Equal(got, data[tailStart:]) {
		t.Fatalf("tail bytes mismatch after overflow")
	}
}
