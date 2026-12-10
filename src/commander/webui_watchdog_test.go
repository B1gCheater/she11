package commander

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestStallWatchdogFires(t *testing.T) {
	var fired atomic.Bool
	w := newStallWatchdog(20*time.Millisecond, func() { fired.Store(true) })
	defer w.Stop()
	time.Sleep(120 * time.Millisecond)
	if !fired.Load() {
		t.Fatal("watchdog did not fire")
	}
}

func TestStallWatchdogKickExtends(t *testing.T) {
	var fired atomic.Bool
	w := newStallWatchdog(60*time.Millisecond, func() { fired.Store(true) })
	defer w.Stop()
	for i := 0; i < 4; i++ {
		time.Sleep(30 * time.Millisecond)
		w.Kick()
	}
	if fired.Load() {
		t.Fatal("watchdog fired despite activity")
	}
}

func TestStallWatchdogStop(t *testing.T) {
	var fired atomic.Bool
	w := newStallWatchdog(20*time.Millisecond, func() { fired.Store(true) })
	w.Stop()
	time.Sleep(100 * time.Millisecond)
	if fired.Load() {
		t.Fatal("watchdog fired after Stop")
	}
}
