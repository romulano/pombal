package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"pombal/internal/core"
	"pombal/internal/provider"
	"pombal/internal/store"
)

type fakeProvider struct {
	name      string
	createErr error
	custom    bool

	mu   sync.Mutex
	msgs []core.MessageSummary
}

func (f *fakeProvider) Name() string        { return f.name }
func (f *fakeProvider) Kind() provider.Kind { return provider.KindAPI }
func (f *fakeProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomName: f.custom}
}
func (f *fakeProvider) CreateInbox(_ context.Context, o provider.InboxOptions) (*core.Inbox, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	local := o.Name
	if local == "" {
		local = "rand"
	}
	return &core.Inbox{Address: local + "@" + f.name + ".test", Credentials: map[string]string{"k": "v"}}, nil
}
func (f *fakeProvider) ListMessages(_ context.Context, in *core.Inbox) ([]core.MessageSummary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in.Credentials["k"] = "refreshed"
	return append([]core.MessageSummary(nil), f.msgs...), nil
}
func (f *fakeProvider) GetMessage(_ context.Context, _ *core.Inbox, id string) (*core.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.msgs {
		if m.ID == id {
			return &core.Message{MessageSummary: m, Text: "Seu código é 246810"}, nil
		}
	}
	return nil, core.ErrNotFound
}
func (f *fakeProvider) DeleteMessage(context.Context, *core.Inbox, string) error { return nil }
func (f *fakeProvider) DeleteInbox(context.Context, *core.Inbox) error           { return nil }
func (f *fakeProvider) Health(context.Context) error                             { return f.createErr }

func (f *fakeProvider) deliver(m core.MessageSummary) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append([]core.MessageSummary{m}, f.msgs...)
}

func newService(ps ...provider.Provider) (*Service, store.Store) {
	reg := provider.NewRegistry()
	for _, p := range ps {
		reg.Register(p)
	}
	st := store.NewMemory()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(reg, st, Config{PollInterval: 10 * time.Millisecond, BreakerThreshold: 2, BreakerCooldown: time.Hour}, log), st
}

func TestAutoFallbackAndBreaker(t *testing.T) {
	bad := &fakeProvider{name: "bad", createErr: core.ErrUnavailable}
	good := &fakeProvider{name: "good"}
	svc, _ := newService(bad, good)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		in, err := svc.CreateInbox(ctx, CreateRequest{Provider: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		if in.Provider != "good" {
			t.Fatalf("expected fallback to good, got %s", in.Provider)
		}
	}
	for _, st := range svc.Providers(ctx, false) {
		if st.Name == "bad" && st.State != StateDown {
			t.Fatalf("bad provider should be down, got %s", st.State)
		}
	}
}

func TestAllProvidersFail(t *testing.T) {
	svc, _ := newService(&fakeProvider{name: "a", createErr: core.ErrUnavailable})
	_, err := svc.CreateInbox(context.Background(), CreateRequest{})
	var ae *AttemptError
	if !errors.As(err, &ae) || !errors.Is(err, core.ErrNoProvider) {
		t.Fatalf("expected AttemptError, got %v", err)
	}
}

func TestCustomNameSkipsUnsupported(t *testing.T) {
	svc, _ := newService(&fakeProvider{name: "nocustom"}, &fakeProvider{name: "custom", custom: true})
	in, err := svc.CreateInbox(context.Background(), CreateRequest{Name: "Meu"})
	if err != nil {
		t.Fatal(err)
	}
	if in.Provider != "custom" || in.Address != "meu@custom.test" {
		t.Fatalf("unexpected %+v", in)
	}
	if _, err := svc.CreateInbox(context.Background(), CreateRequest{Provider: "nocustom", Name: "x"}); !errors.Is(err, core.ErrNotSupported) {
		t.Fatalf("expected not supported, got %v", err)
	}
}

func TestCredentialChangesArePersisted(t *testing.T) {
	p := &fakeProvider{name: "p"}
	svc, st := newService(p)
	ctx := context.Background()
	in, _ := svc.CreateInbox(ctx, CreateRequest{})
	if _, err := svc.ListMessages(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	saved, _ := st.GetInbox(ctx, in.ID)
	if saved.Credentials["k"] != "refreshed" {
		t.Fatalf("credentials not persisted: %v", saved.Credentials)
	}
}

func TestWaitReturnsMatchingMessageWithExtraction(t *testing.T) {
	p := &fakeProvider{name: "p"}
	svc, _ := newService(p)
	ctx := context.Background()
	in, _ := svc.CreateInbox(ctx, CreateRequest{})

	p.deliver(core.MessageSummary{ID: "old", Subject: "Newsletter", ReceivedAt: time.Now()})
	go func() {
		time.Sleep(50 * time.Millisecond)
		p.deliver(core.MessageSummary{ID: "otp", Subject: "Seu código", From: core.Address{Address: "no-reply@loja.com"}, ReceivedAt: time.Now()})
	}()

	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	msg, err := svc.Wait(wctx, in.ID, Filter{From: "loja.com"})
	if err != nil {
		t.Fatal(err)
	}
	if msg.ID != "otp" || msg.Extracted == nil || msg.Extracted.OTP != "246810" {
		t.Fatalf("unexpected %+v / %+v", msg, msg.Extracted)
	}

	tctx, cancel2 := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel2()
	if _, err := svc.Wait(tctx, in.ID, Filter{Subject: "never"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline, got %v", err)
	}
	for _, st := range svc.Providers(ctx, false) {
		if st.State != StateUp {
			t.Fatalf("timeouts must not trip the breaker, got %s", st.State)
		}
	}
}
