package service

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"pombal/internal/core"
	"pombal/internal/extract"
	"pombal/internal/provider"
	"pombal/internal/store"
)

type Config struct {
	PollInterval     time.Duration
	BreakerThreshold int
	BreakerCooldown  time.Duration
	ExpiredRetention time.Duration
}

type Service struct {
	reg      *provider.Registry
	store    store.Store
	cfg      Config
	log      *slog.Logger
	breakers map[string]*breaker
	locks    [256]sync.Mutex
}

func New(reg *provider.Registry, st store.Store, cfg Config, log *slog.Logger) *Service {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 3 * time.Second
	}
	if cfg.BreakerThreshold <= 0 {
		cfg.BreakerThreshold = 3
	}
	if cfg.BreakerCooldown <= 0 {
		cfg.BreakerCooldown = time.Minute
	}
	if cfg.ExpiredRetention <= 0 {
		cfg.ExpiredRetention = 24 * time.Hour
	}
	s := &Service{reg: reg, store: st, cfg: cfg, log: log, breakers: map[string]*breaker{}}
	for _, p := range reg.Ordered() {
		s.breakers[p.Name()] = newBreaker(cfg.BreakerThreshold, cfg.BreakerCooldown)
	}
	return s
}

func (s *Service) lock(id string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	m := &s.locks[h.Sum32()%uint32(len(s.locks))]
	m.Lock()
	return m.Unlock
}

// ---- providers --------------------------------------------------------------

type ProviderStatus struct {
	Name         string                `json:"name"`
	Kind         provider.Kind         `json:"kind"`
	Capabilities provider.Capabilities `json:"capabilities"`
	State        BreakerState          `json:"state"`
	LastError    string                `json:"last_error,omitempty"`
	LastErrorAt  *time.Time            `json:"last_error_at,omitempty"`
	LastOKAt     *time.Time            `json:"last_ok_at,omitempty"`
}

// Providers reports the status of every provider. With check=true each
// provider is probed live (in parallel) before reporting.
func (s *Service) Providers(ctx context.Context, check bool) []ProviderStatus {
	ps := s.reg.Ordered()
	if check {
		var wg sync.WaitGroup
		for _, p := range ps {
			wg.Add(1)
			go func(p provider.Provider) {
				defer wg.Done()
				cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
				s.breakers[p.Name()].record(p.Health(cctx))
			}(p)
		}
		wg.Wait()
	}
	out := make([]ProviderStatus, 0, len(ps))
	for _, p := range ps {
		st, lastErr, errAt, okAt := s.breakers[p.Name()].snapshot()
		ps := ProviderStatus{Name: p.Name(), Kind: p.Kind(), Capabilities: p.Capabilities(), State: st, LastError: lastErr}
		if !errAt.IsZero() {
			ps.LastErrorAt = &errAt
		}
		if !okAt.IsZero() {
			ps.LastOKAt = &okAt
		}
		out = append(out, ps)
	}
	return out
}

// ---- inboxes ----------------------------------------------------------------

type CreateRequest struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
}

type AttemptError struct {
	Attempts map[string]string
}

func (e *AttemptError) Error() string {
	names := make([]string, 0, len(e.Attempts))
	for n := range e.Attempts {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, n+": "+e.Attempts[n])
	}
	return "all providers failed (" + strings.Join(parts, "; ") + ")"
}

func (e *AttemptError) Unwrap() error { return core.ErrNoProvider }

func (s *Service) CreateInbox(ctx context.Context, req CreateRequest) (*core.Inbox, error) {
	req.Name = strings.TrimSpace(strings.ToLower(req.Name))
	name := strings.TrimSpace(strings.ToLower(req.Provider))
	if name != "" && name != "auto" {
		p, err := s.reg.Get(name)
		if err != nil {
			return nil, err
		}
		if req.Name != "" && !p.Capabilities().CustomName {
			return nil, fmt.Errorf("%w: provider %s does not support custom names", core.ErrNotSupported, name)
		}
		return s.create(ctx, p, req.Name)
	}

	attempts := map[string]string{}
	for _, p := range s.reg.Ordered() {
		if req.Name != "" && !p.Capabilities().CustomName {
			continue
		}
		if !s.breakers[p.Name()].allow() {
			attempts[p.Name()] = "circuit open"
			continue
		}
		in, err := s.create(ctx, p, req.Name)
		if err == nil {
			return in, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		attempts[p.Name()] = err.Error()
		s.log.Warn("create inbox failed, trying next provider", "provider", p.Name(), "err", err)
	}
	return nil, &AttemptError{Attempts: attempts}
}

func (s *Service) create(ctx context.Context, p provider.Provider, name string) (*core.Inbox, error) {
	in, err := p.CreateInbox(ctx, provider.InboxOptions{Name: name})
	if ctx.Err() == nil {
		s.breakers[p.Name()].record(err)
	}
	if err != nil {
		return nil, err
	}
	in.ID = core.NewID()
	in.Provider = p.Name()
	in.CreatedAt = time.Now().UTC()
	in.PublicInbox = in.PublicInbox || p.Capabilities().PublicInbox
	if in.Credentials == nil {
		in.Credentials = map[string]string{}
	}
	if err := s.store.CreateInbox(ctx, in); err != nil {
		return nil, fmt.Errorf("save inbox: %w", err)
	}
	s.log.Info("inbox created", "id", in.ID, "provider", in.Provider)
	return in, nil
}

func (s *Service) GetInbox(ctx context.Context, id string) (*core.Inbox, error) {
	return s.store.GetInbox(ctx, id)
}

// withInbox loads the inbox, runs fn against its provider while holding the
// per-inbox lock, records provider health and persists credential changes.
func (s *Service) withInbox(ctx context.Context, id string, fn func(provider.Provider, *core.Inbox) error) (*core.Inbox, error) {
	unlock := s.lock(id)
	defer unlock()

	in, err := s.store.GetInbox(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.reg.Get(in.Provider)
	if err != nil {
		return nil, fmt.Errorf("%w: provider %s is not enabled", core.ErrUnavailable, in.Provider)
	}
	before := *in
	beforeCreds := maps.Clone(in.Credentials)

	err = fn(p, in)
	if ctx.Err() == nil {
		s.breakers[p.Name()].record(err)
	}

	if !maps.Equal(beforeCreds, in.Credentials) || before.Address != in.Address || !sameTime(before.ExpiresAt, in.ExpiresAt) {
		if uerr := s.store.UpdateInbox(context.WithoutCancel(ctx), in); uerr != nil {
			s.log.Error("persist inbox", "id", id, "err", uerr)
		}
	}
	return in, err
}

func (s *Service) ListMessages(ctx context.Context, id string) ([]core.MessageSummary, error) {
	var msgs []core.MessageSummary
	_, err := s.withInbox(ctx, id, func(p provider.Provider, in *core.Inbox) error {
		var err error
		msgs, err = p.ListMessages(ctx, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].ReceivedAt.After(msgs[j].ReceivedAt) })
	if msgs == nil {
		msgs = []core.MessageSummary{}
	}
	return msgs, nil
}

func (s *Service) GetMessage(ctx context.Context, id, msgID string) (*core.Message, error) {
	var msg *core.Message
	_, err := s.withInbox(ctx, id, func(p provider.Provider, in *core.Inbox) error {
		var err error
		msg, err = p.GetMessage(ctx, in, msgID)
		return err
	})
	if err != nil {
		return nil, err
	}
	msg.Extracted = extract.Merge(msg.Extracted, extract.From(msg.Subject, msg.Text, msg.HTML))
	return msg, nil
}

func (s *Service) DeleteMessage(ctx context.Context, id, msgID string) error {
	_, err := s.withInbox(ctx, id, func(p provider.Provider, in *core.Inbox) error {
		return p.DeleteMessage(ctx, in, msgID)
	})
	return err
}

// DeleteInbox removes the inbox at the provider (best effort) and locally.
func (s *Service) DeleteInbox(ctx context.Context, id string) error {
	_, err := s.withInbox(ctx, id, func(p provider.Provider, in *core.Inbox) error {
		if perr := p.DeleteInbox(ctx, in); perr != nil && !errors.Is(perr, core.ErrNotSupported) {
			s.log.Warn("provider delete inbox failed", "id", id, "provider", p.Name(), "err", perr)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.store.DeleteInbox(ctx, id)
}

// ---- waiting & streaming ----------------------------------------------------------

type Filter struct {
	From    string
	Subject string
	Since   time.Time
	Exclude map[string]bool
}

func (f Filter) match(m core.MessageSummary) bool {
	if f.Exclude[m.ID] {
		return false
	}
	if !f.Since.IsZero() && !m.ReceivedAt.IsZero() && m.ReceivedAt.Before(f.Since) {
		return false
	}
	if f.From != "" {
		from := strings.ToLower(m.From.Address + " " + m.From.Name)
		if !strings.Contains(from, strings.ToLower(f.From)) {
			return false
		}
	}
	if f.Subject != "" && !strings.Contains(strings.ToLower(m.Subject), strings.ToLower(f.Subject)) {
		return false
	}
	return true
}

// Wait polls the inbox until a message matching the filter arrives (oldest
// match first) or the context ends. It returns the full message.
func (s *Service) Wait(ctx context.Context, id string, f Filter) (*core.Message, error) {
	for {
		msgs, err := s.ListMessages(ctx, id)
		if err != nil && !isTransient(err) {
			return nil, err
		}
		for i := len(msgs) - 1; i >= 0; i-- {
			if f.match(msgs[i]) {
				return s.GetMessage(ctx, id, msgs[i].ID)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(s.cfg.PollInterval):
		}
	}
}

// Stream calls emit for every message not seen before until ctx ends.
func (s *Service) Stream(ctx context.Context, id string, emit func(core.MessageSummary) error) error {
	seen := map[string]bool{}
	for {
		msgs, err := s.ListMessages(ctx, id)
		if err != nil && !isTransient(err) {
			return err
		}
		for i := len(msgs) - 1; i >= 0; i-- {
			if seen[msgs[i].ID] {
				continue
			}
			seen[msgs[i].ID] = true
			if err := emit(msgs[i]); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(s.cfg.PollInterval):
		}
	}
}

func isTransient(err error) bool {
	return errors.Is(err, core.ErrUnavailable) || errors.Is(err, core.ErrRateLimited)
}

// ---- housekeeping ---------------------------------------------------------------

// RunJanitor periodically deletes inboxes that expired long ago.
func (s *Service) RunJanitor(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := s.store.DeleteExpired(ctx, time.Now().Add(-s.cfg.ExpiredRetention))
			if err != nil {
				s.log.Error("janitor", "err", err)
			} else if n > 0 {
				s.log.Info("janitor removed expired inboxes", "count", n)
			}
		}
	}
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
