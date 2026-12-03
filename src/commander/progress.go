package commander

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// progress renders transfer progress without a flag switch: an updating bar on
// a terminal, throttled text lines when redirected, and JSON events under -j.
// stdout is reserved for the final result, so everything here goes to stderr.
type progress struct {
	mu       sync.Mutex
	label    string
	total    int64
	done     int64
	start    time.Time
	lastDraw time.Time
	lastDone int64
	ttys     bool
	json     bool
	finished bool
}

func newProgress(label string, total int64, jsonOut bool) *progress {
	return &progress{
		label: label,
		total: total,
		start: time.Now(),
		ttys:  !jsonOut && term.IsTerminal(int(os.Stderr.Fd())),
		json:  jsonOut,
	}
}

func (p *progress) update(done int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.done = done
	now := time.Now()
	interval := 80 * time.Millisecond
	if !p.ttys {
		interval = time.Second
	}
	if now.Sub(p.lastDraw) < interval && (p.total <= 0 || done < p.total) {
		return
	}
	speed := float64(done-p.lastDone) / now.Sub(p.lastDraw).Seconds()
	p.lastDraw, p.lastDone = now, done

	if p.json {
		_ = json.NewEncoder(os.Stderr).Encode(map[string]interface{}{
			"event":         "progress",
			"done":          done,
			"total":         p.total,
			"bytes_per_sec": int64(speed),
		})
		return
	}
	line := p.render(speed)
	if p.ttys {
		fmt.Fprintf(os.Stderr, "\r\x1b[K%s", line)
	} else {
		fmt.Fprintln(os.Stderr, line)
	}
}

func (p *progress) finish(status string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.finished = true
	elapsed := time.Since(p.start)
	avg := 0.0
	if elapsed > 0 {
		avg = float64(p.done) / elapsed.Seconds()
	}
	if p.json {
		_ = json.NewEncoder(os.Stderr).Encode(map[string]interface{}{
			"event":         "done",
			"done":          p.done,
			"total":         p.total,
			"bytes_per_sec": int64(avg),
			"duration_ms":   elapsed.Milliseconds(),
		})
		return
	}
	if p.ttys {
		fmt.Fprint(os.Stderr, "\r\x1b[K")
	}
	fmt.Fprintf(os.Stderr, "%s: %s %s in %s (%s/s)\n",
		p.label, status, humanBytes(p.done), elapsed.Round(time.Millisecond), humanBytes(int64(avg)))
}

func (p *progress) render(speed float64) string {
	if p.total > 0 {
		frac := float64(p.done) / float64(p.total)
		if frac > 1 {
			frac = 1
		}
		const width = 24
		filled := int(frac * width)
		bar := strings.Repeat("=", filled) + strings.Repeat("-", width-filled)
		eta := ""
		if speed > 1 {
			remaining := float64(p.total-p.done) / speed
			eta = " ETA " + (time.Duration(remaining) * time.Second).Round(time.Second).String()
		}
		return fmt.Sprintf("%s [%s] %3.0f%% %s/%s %s/s%s",
			p.label, bar, frac*100, humanBytes(p.done), humanBytes(p.total), humanBytes(int64(speed)), eta)
	}
	return fmt.Sprintf("%s %s %s/s", p.label, humanBytes(p.done), humanBytes(int64(speed)))
}

func humanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for x := n / unit; x >= unit; x /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
