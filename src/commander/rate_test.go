package commander

import (
	"context"
	"testing"
	"time"
)

func TestRateLimiterPaces(t *testing.T) {
	l := newRateLimiter(2000) // 2 KB/s: 200 bytes = 100ms
	start := time.Now()
	if err := l.wait(context.Background(), 200); err != nil {
		t.Fatal(err)
	}
	d := time.Since(start)
	if d < 80*time.Millisecond {
		t.Fatalf("wait returned too fast: %v", d)
	}
	if d > time.Second {
		t.Fatalf("wait returned too slowly: %v", d)
	}
}

func TestRateLimiterUnlimited(t *testing.T) {
	l := newRateLimiter(0)
	start := time.Now()
	if err := l.wait(context.Background(), 1<<20); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 50*time.Millisecond {
		t.Fatal("rate 0 must not wait")
	}
}

func TestRateLimiterCancellationInterruptsWait(t *testing.T) {
	l := newRateLimiter(1) // 1000 bytes would take ~1000s
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.wait(ctx, 1000) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled wait returned nil")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt the wait")
	}
}
