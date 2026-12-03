package commander

import (
	"context"
	"io"
	"sync"
	"time"
)

// rateLimiter paces bytes to an average of rate bytes per second. A zero or
// negative rate disables it. It uses a virtual clock rather than a token
// bucket: each reservation schedules the next allowed time and the caller
// sleeps until then. Idle gaps reset the clock, so a network stall never
// accumulates a burst debt.
type rateLimiter struct {
	rate float64 // bytes per second; <= 0 means unlimited
	mu   sync.Mutex
	next time.Time
}

func newRateLimiter(bytesPerSec int64) *rateLimiter {
	return &rateLimiter{rate: float64(bytesPerSec)}
}

func (l *rateLimiter) enabled() bool {
	return l != nil && l.rate > 0
}

// wait reserves n bytes of time. A cancelled context aborts the sleep
// immediately, which is what makes Ctrl-C and MCP cancellation feel instant
// even at very low rates.
func (l *rateLimiter) wait(ctx context.Context, n int) error {
	if !l.enabled() || n <= 0 {
		return nil
	}
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	l.next = l.next.Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
	delay := time.Until(l.next)
	l.mu.Unlock()
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// rateWriter paces the bytes before they reach the stream. One second worth is
// the largest chunk it waits for, so a low rate still emits data regularly
// instead of sleeping past an idle timeout.
type rateWriter struct {
	w   io.Writer
	lim *rateLimiter
	ctx context.Context
	// chunk is the largest number of bytes reserved in one wait.
	chunk int
}

func newRateWriter(w io.Writer, bytesPerSec int64, ctx context.Context) io.Writer {
	if bytesPerSec <= 0 {
		return w
	}
	if ctx == nil {
		ctx = context.Background()
	}
	chunk := int(bytesPerSec)
	if chunk < 1 {
		chunk = 1
	}
	return &rateWriter{w: w, lim: newRateLimiter(bytesPerSec), ctx: ctx, chunk: chunk}
}

func (r *rateWriter) Write(p []byte) (int, error) {
	if !r.lim.enabled() {
		return r.w.Write(p)
	}
	written := 0
	for written < len(p) {
		n := len(p) - written
		if n > r.chunk {
			n = r.chunk
		}
		if err := r.lim.wait(r.ctx, n); err != nil {
			return written, err
		}
		got, err := r.w.Write(p[written : written+n])
		written += got
		if err != nil {
			return written, err
		}
		if got == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

// rateReader paces the consumer. The read itself may return up to one second
// worth of data (the initial burst the user accepted for downloads), then the
// caller waits before reading again. Backpressure keeps the sender in check.
type rateReader struct {
	r   io.Reader
	lim *rateLimiter
	ctx context.Context
	max int
}

func newRateReader(r io.Reader, bytesPerSec int64, ctx context.Context) io.Reader {
	if bytesPerSec <= 0 {
		return r
	}
	if ctx == nil {
		ctx = context.Background()
	}
	max := int(bytesPerSec)
	if max < 1 {
		max = 1
	}
	return &rateReader{r: r, lim: newRateLimiter(bytesPerSec), ctx: ctx, max: max}
}

func (r *rateReader) Read(p []byte) (int, error) {
	if !r.lim.enabled() {
		return r.r.Read(p)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(p) > r.max {
		p = p[:r.max]
	}
	n, err := r.r.Read(p)
	if n > 0 {
		if werr := r.lim.wait(r.ctx, n); werr != nil {
			return 0, werr
		}
	}
	return n, err
}
