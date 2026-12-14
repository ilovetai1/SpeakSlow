package main

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

const maxBufferedPCM = 64000 // 2 seconds of mono PCM16 at 16 kHz

// A single consumer ACKs the preceding bytes by asking for its next read.
// The cap includes the in-flight packet until disk and recognizer have returned.
type pcmStream struct {
	ctx      context.Context
	cancel   context.CancelCauseFunc
	queue    chan []byte
	mu       sync.Mutex
	pending  int
	closed   bool
	tail     []byte
	inFlight int
}

func newPCM(ctx context.Context, cancel context.CancelCauseFunc) *pcmStream {
	return &pcmStream{ctx: ctx, cancel: cancel, queue: make(chan []byte, 256)}
}
func (p *pcmStream) push(b []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.ctx.Err() != nil {
		return
	}
	if len(b) == 0 || len(b)%2 != 0 || len(b) > 6400 {
		p.cancel(errors.New("audio_format"))
		return
	}
	if p.pending+len(b) > maxBufferedPCM {
		p.cancel(errors.New("audio_backpressure"))
		return
	}
	select {
	case p.queue <- append([]byte(nil), b...):
		p.pending += len(b)
	default:
		p.cancel(errors.New("audio_backpressure"))
	}
}
func (p *pcmStream) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		p.closed = true
		close(p.queue)
	}
}
func (p *pcmStream) Read(b []byte) (int, error) {
	p.mu.Lock()
	p.pending -= p.inFlight
	p.inFlight = 0
	p.mu.Unlock()
	if err := context.Cause(p.ctx); err != nil {
		return 0, err
	}
	if len(p.tail) == 0 {
		select {
		case <-p.ctx.Done():
			return 0, context.Cause(p.ctx)
		case packet, ok := <-p.queue:
			if !ok {
				return 0, io.EOF
			}
			p.tail = packet
		case <-time.After(30 * time.Second):
			return 0, errors.New("capture_timeout")
		}
	}
	n := copy(b, p.tail)
	p.tail = p.tail[n:]
	p.inFlight = n
	return n, nil
}

// drain runs on the single reader after capture has been interrupted. Bytes
// handed out by Read are already owned by the spool and are never replayed.
func (p *pcmStream) drain(write func([]byte) error) error {
	p.close()
	if len(p.tail) > 0 {
		if e := write(p.tail); e != nil {
			return e
		}
		p.tail = nil
	}
	for packet := range p.queue {
		if e := write(packet); e != nil {
			return e
		}
	}
	return nil
}
