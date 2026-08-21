package notify

import (
	"context"
	"sync"
)

type Message struct {
	ID      int64
	To      string
	Subject string
	Text    string
	HTML    string
	Headers map[string]string
}

type Sender interface {
	Send(ctx context.Context, msgs []Message) []error
}

type MemorySender struct {
	mu sync.Mutex

	Sent    []Message
	FailTo  map[string]error
	FailAll error
}

func (m *MemorySender) Send(_ context.Context, msgs []Message) []error {
	m.mu.Lock()
	defer m.mu.Unlock()

	errs := make([]error, len(msgs))
	for i, msg := range msgs {
		if m.FailAll != nil {
			errs[i] = m.FailAll
			continue
		}
		if err := m.FailTo[msg.To]; err != nil {
			errs[i] = err
			continue
		}
		m.Sent = append(m.Sent, msg)
	}
	return errs
}

func (m *MemorySender) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.Sent)
}
