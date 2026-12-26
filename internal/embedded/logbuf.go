package embedded

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"sync"
	"time"
)

// LogEntry represents a single captured log line from the embedded engine or helper commands.
type LogEntry struct {
	Time   string `json:"time"`
	Source string `json:"source"` // "server", "pull", "voice", "system"
	Line   string `json:"line"`
}

type logBuffer struct {
	mu      sync.Mutex
	max     int
	entries []LogEntry
	onAdd   func(LogEntry)
}

func newLogBuffer(max int, onAdd func(LogEntry)) *logBuffer {
	if max <= 0 {
		max = 400
	}
	return &logBuffer{
		max:     max,
		entries: make([]LogEntry, 0, max),
		onAdd:   onAdd,
	}
}

func (b *logBuffer) Add(source, line string) LogEntry {
	cleaned := strings.TrimSpace(line)
	if cleaned == "" {
		return LogEntry{}
	}
	entry := LogEntry{
		Time:   time.Now().Format("15:04:05"),
		Source: source,
		Line:   cleaned,
	}
	b.mu.Lock()
	if len(b.entries) >= b.max {
		copy(b.entries, b.entries[1:])
		b.entries[len(b.entries)-1] = entry
	} else {
		b.entries = append(b.entries, entry)
	}
	cb := b.onAdd
	b.mu.Unlock()

	if cb != nil {
		cb(entry)
	}
	return entry
}

func (b *logBuffer) List() []LogEntry {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := make([]LogEntry, len(b.entries))
	copy(cp, b.entries)
	return cp
}

func (b *logBuffer) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = b.entries[:0]
}

// scanLinesCR splits on either \n or \r so curl progress lines don't accumulate unboundedly.
func scanLinesCR(data []byte, atEOF bool) (advance int, token []byte, err error) {
	if atEOF && len(data) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		adv := i + 1
		if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			adv = i + 2
		}
		return adv, data[:i], nil
	}
	if atEOF {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func streamLogs(r io.Reader, source string, buf *logBuffer, onLine func(string)) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	scanner.Split(scanLinesCR)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		buf.Add(source, line)
		if onLine != nil {
			onLine(line)
		}
	}
}
