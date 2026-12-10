package commander

import (
	"sync"
	"time"
)

// stallWatchdog calls fire when Kick has not been called for timeout. It is
// used by the WebUI transfer paths that must fail fast instead of leaving a
// spinner on screen while a remote stream sits half-open.
type stallWatchdog struct {
	timeout time.Duration
	fire    func()
	kick    chan struct{}
	stop    chan struct{}
	once    sync.Once
}

func newStallWatchdog(timeout time.Duration, fire func()) *stallWatchdog {
	w := &stallWatchdog{
		timeout: timeout,
		fire:    fire,
		kick:    make(chan struct{}, 1),
		stop:    make(chan struct{}),
	}
	go w.loop()
	return w
}

func (w *stallWatchdog) loop() {
	t := time.NewTimer(w.timeout)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			w.fire()
			return
		case <-w.kick:
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(w.timeout)
		case <-w.stop:
			return
		}
	}
}

// Kick restarts the timer. It never blocks: overlapping kicks collapse into
// one reset, which is all a progress callback needs.
func (w *stallWatchdog) Kick() {
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Stop disarms the watchdog. Safe to call more than once.
func (w *stallWatchdog) Stop() {
	w.once.Do(func() { close(w.stop) })
}
