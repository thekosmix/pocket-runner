package logbus

import (
	"sync"
	"time"
)

type Event struct {
	ID         int64  `json:"id"`
	Timestamp  string `json:"timestamp"`
	Level      string `json:"level"`
	Kind       string `json:"kind"` // "server", "run", "mcp", "pack"
	Message    string `json:"message"`
	Language   string `json:"language,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	ExitCode   int    `json:"exit_code,omitempty"`
	TimedOut   bool   `json:"timed_out,omitempty"`
}

type Bus struct {
	mu      sync.RWMutex
	cap     int
	nextID  int64
	events  []Event
	subs    map[int]chan Event
	nextSub int
}

func New(capacity int) *Bus {
	if capacity <= 0 {
		capacity = 200
	}
	return &Bus{
		cap:    capacity,
		events: make([]Event, 0, capacity),
		subs:   make(map[int]chan Event),
	}
}

func (b *Bus) Publish(ev Event) Event {
	b.mu.Lock()
	b.nextID++
	ev.ID = b.nextID
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	if ev.Level == "" {
		ev.Level = "info"
	}
	if len(b.events) >= b.cap {
		copy(b.events, b.events[1:])
		b.events[len(b.events)-1] = ev
	} else {
		b.events = append(b.events, ev)
	}
	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
			// Drop if subscriber is too slow to prevent blocking server
		}
	}
	b.mu.Unlock()
	return ev
}

func (b *Bus) Recent() []Event {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]Event, len(b.events))
	copy(out, b.events)
	return out
}

func (b *Bus) Subscribe() (<-chan Event, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextSub++
	id := b.nextSub
	ch := make(chan Event, 32)
	b.subs[id] = ch
	unsub := func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if c, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(c)
		}
	}
	return ch, unsub
}
