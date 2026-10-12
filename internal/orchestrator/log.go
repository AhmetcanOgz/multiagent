package orchestrator

import (
	"fmt"
	"sync"
	"time"
)

// LogEntry tek bir log satırı.
type LogEntry struct {
	Seq  int
	Time time.Time
	Text string
}

// LogBuffer son N log satırını tutan, eşzamanlı güvenli halka tampon.
type LogBuffer struct {
	mu      sync.Mutex
	entries []LogEntry
	max     int
	seq     int
	echo    func(LogEntry) // headless modda stdout'a basmak için (nil olabilir)
}

func NewLogBuffer(max int, echo func(LogEntry)) *LogBuffer {
	if max <= 0 {
		max = 500
	}
	return &LogBuffer{max: max, echo: echo}
}

func (l *LogBuffer) Printf(format string, args ...any) {
	l.mu.Lock()
	l.seq++
	e := LogEntry{Seq: l.seq, Time: time.Now(), Text: fmt.Sprintf(format, args...)}
	l.entries = append(l.entries, e)
	if len(l.entries) > l.max {
		l.entries = l.entries[len(l.entries)-l.max:]
	}
	echo := l.echo
	l.mu.Unlock()
	if echo != nil {
		echo(e)
	}
}

// Tail son n satırı döndürür.
func (l *LogBuffer) Tail(n int) []LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || n > len(l.entries) {
		n = len(l.entries)
	}
	return append([]LogEntry(nil), l.entries[len(l.entries)-n:]...)
}
