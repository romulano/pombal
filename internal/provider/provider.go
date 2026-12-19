package provider

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"pombal/internal/core"
)

type Kind string

const (
	KindAPI    Kind = "api"
	KindBot    Kind = "bot"
	KindHybrid Kind = "hybrid"
)

type Capabilities struct {
	CustomName    bool `json:"custom_name"`
	DeleteMessage bool `json:"delete_message"`
	DeleteInbox   bool `json:"delete_inbox"`
	PublicInbox   bool `json:"public_inbox"`
	Extraction    bool `json:"native_extraction"`
}

type InboxOptions struct {
	Name string
}

type Provider interface {
	Name() string
	Kind() Kind
	Capabilities() Capabilities
	CreateInbox(ctx context.Context, opts InboxOptions) (*core.Inbox, error)
	ListMessages(ctx context.Context, in *core.Inbox) ([]core.MessageSummary, error)
	GetMessage(ctx context.Context, in *core.Inbox, id string) (*core.Message, error)
	DeleteMessage(ctx context.Context, in *core.Inbox, id string) error
	DeleteInbox(ctx context.Context, in *core.Inbox) error
	Health(ctx context.Context) error
}

type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
	order     []string
}

func NewRegistry() *Registry {
	return &Registry{providers: map[string]Provider{}}
}

func (r *Registry) Register(p Provider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[p.Name()]; exists {
		panic(fmt.Sprintf("provider %q registered twice", p.Name()))
	}
	r.providers[p.Name()] = p
	r.order = append(r.order, p.Name())
}

func (r *Registry) Get(name string) (Provider, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", core.ErrUnknownProvider, name)
	}
	return p, nil
}

func (r *Registry) Ordered() []Provider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Provider, 0, len(r.order))
	for _, n := range r.order {
		out = append(out, r.providers[n])
	}
	return out
}

func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := append([]string(nil), r.order...)
	sort.Strings(names)
	return names
}
