package store

import (
	"context"
	"maps"
	"sync"
	"time"

	"pombal/internal/core"
)

type Store interface {
	CreateInbox(ctx context.Context, in *core.Inbox) error
	GetInbox(ctx context.Context, id string) (*core.Inbox, error)
	UpdateInbox(ctx context.Context, in *core.Inbox) error
	DeleteInbox(ctx context.Context, id string) error
	DeleteExpired(ctx context.Context, before time.Time) (int64, error)
	GetSetting(ctx context.Context, key string) (string, error)
	PutSetting(ctx context.Context, key, value string) error
	Ping(ctx context.Context) error
	Close()
}

// Memory is an in-process Store for tests and local development.
type Memory struct {
	mu       sync.RWMutex
	inboxes  map[string]*core.Inbox
	settings map[string]string
}

func NewMemory() *Memory {
	return &Memory{inboxes: map[string]*core.Inbox{}, settings: map[string]string{}}
}

func clone(in *core.Inbox) *core.Inbox {
	c := *in
	c.Credentials = maps.Clone(in.Credentials)
	if c.Credentials == nil {
		c.Credentials = map[string]string{}
	}
	if in.ExpiresAt != nil {
		t := *in.ExpiresAt
		c.ExpiresAt = &t
	}
	return &c
}

func (m *Memory) CreateInbox(_ context.Context, in *core.Inbox) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inboxes[in.ID] = clone(in)
	return nil
}

func (m *Memory) GetInbox(_ context.Context, id string) (*core.Inbox, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	in, ok := m.inboxes[id]
	if !ok {
		return nil, core.ErrNotFound
	}
	return clone(in), nil
}

func (m *Memory) UpdateInbox(_ context.Context, in *core.Inbox) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.inboxes[in.ID]; !ok {
		return core.ErrNotFound
	}
	m.inboxes[in.ID] = clone(in)
	return nil
}

func (m *Memory) DeleteInbox(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.inboxes[id]; !ok {
		return core.ErrNotFound
	}
	delete(m.inboxes, id)
	return nil
}

func (m *Memory) DeleteExpired(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for id, in := range m.inboxes {
		if in.ExpiresAt != nil && in.ExpiresAt.Before(before) {
			delete(m.inboxes, id)
			n++
		}
	}
	return n, nil
}

func (m *Memory) GetSetting(_ context.Context, key string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.settings[key]
	if !ok {
		return "", core.ErrNotFound
	}
	return v, nil
}

func (m *Memory) PutSetting(_ context.Context, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings[key] = value
	return nil
}

func (m *Memory) Ping(context.Context) error { return nil }
func (m *Memory) Close()                     {}
