package dropmail

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"pombal/internal/httpx"
	"pombal/internal/provider"
	"pombal/internal/store"
)

type fake struct {
	generated   atomic.Int32
	sessionGone atomic.Bool
	restored    atomic.Bool
}

func (f *fake) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/token/generate", func(w http.ResponseWriter, r *http.Request) {
		n := f.generated.Add(1)
		json.NewEncoder(w).Encode(map[string]string{"token": "af_test" + string(rune('0'+n))})
	})
	mux.HandleFunc("POST /api/graphql/-", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer af_expired" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"errors":[{"message":"token_expired","extensions":{"code":"authentication_error"}}]}`))
			return
		}
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		q := req.Query
		switch {
		case strings.Contains(q, "domains"):
			w.Write([]byte(`{"data":{"domains":[{"id":"RG9tYWluOjI"}]}}`))
		case strings.Contains(q, "introduceSession") && strings.Contains(q, "withAddress: false"):
			w.Write([]byte(`{"data":{"introduceSession":{"id":"S2","expiresAt":"2026-12-19T02:00:00+00:00","addresses":[]}}}`))
		case strings.Contains(q, "introduceSession"):
			w.Write([]byte(`{"data":{"introduceSession":{"id":"S1","expiresAt":"2026-12-19T01:23:56+00:00",
				"addresses":[{"id":"A1","address":"oryq@emlhub.com","restoreKey":"rk1"}]}}}`))
		case strings.Contains(q, "restoreAddress"):
			f.restored.Store(true)
			f.sessionGone.Store(false)
			w.Write([]byte(`{"data":{"restoreAddress":{"id":"A2","address":"oryq@emlhub.com","restoreKey":"rk2"}}}`))
		case strings.Contains(q, "session(id"):
			if f.sessionGone.Load() {
				w.Write([]byte(`{"data":{"session":null}}`))
				return
			}
			w.Write([]byte(`{"data":{"session":{"id":"` + req.Variables["id"].(string) + `","expiresAt":"2026-12-19T01:33:56.123+00:00","addresses":[],
				"mails":[{"id":"M1","receivedAt":"2026-12-19T01:20:00+00:00","fromAddr":"bounce@shop.com","toAddr":"oryq@emlhub.com",
				"headerFrom":"Shop <no-reply@shop.com>","headerSubject":"Your code","text":"Code: 482913","html":null,
				"attachments":[],"extracted":{"code":"482913","confirmLink":null,"resetLink":null,"tempPassword":null}}]}}}`))
		case strings.Contains(q, "deleteAddress"):
			w.Write([]byte(`{"data":{"deleteAddress":true}}`))
		default:
			t.Errorf("unexpected query %s", q)
		}
	})
	return mux
}

func TestDropmailFlow(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	st := store.NewMemory()
	ctx := context.Background()
	p := New(Options{BaseURL: srv.URL, Settings: st, Client: httpx.New(httpx.Options{})})

	in, err := p.CreateInbox(ctx, provider.InboxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if in.Address != "oryq@emlhub.com" || in.Credentials["session_id"] != "S1" || in.ExpiresAt == nil {
		t.Fatalf("unexpected inbox %+v", in)
	}
	if v, _ := st.GetSetting(ctx, settingToken); !strings.Contains(v, "af_test1") {
		t.Fatalf("token not persisted: %q", v)
	}

	msgs, err := p.ListMessages(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].From.Address != "no-reply@shop.com" || msgs[0].From.Name != "Shop" {
		t.Fatalf("unexpected list %+v", msgs)
	}
	msg, err := p.GetMessage(ctx, in, "M1")
	if err != nil {
		t.Fatal(err)
	}
	if msg.Extracted == nil || msg.Extracted.OTP != "482913" {
		t.Fatalf("expected native extraction, got %+v", msg.Extracted)
	}

	// Session expired at the provider: address must be restored into a new session.
	f.sessionGone.Store(true)
	if _, err := p.ListMessages(ctx, in); err != nil {
		t.Fatal(err)
	}
	if !f.restored.Load() || in.Credentials["session_id"] != "S2" || in.Credentials["address_id"] != "A2" {
		t.Fatalf("restore not applied: %+v", in.Credentials)
	}
}

func TestDropmailRegeneratesExpiredToken(t *testing.T) {
	f := &fake{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	st := store.NewMemory()
	ctx := context.Background()
	_ = st.PutSetting(ctx, settingToken, `{"token":"af_expired","issued_at":"2099-01-01T00:00:00Z"}`)
	p := New(Options{BaseURL: srv.URL, Settings: st, Client: httpx.New(httpx.Options{})})
	if err := p.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if f.generated.Load() != 1 {
		t.Fatalf("expected one token generation, got %d", f.generated.Load())
	}
}

func TestDropmailRejectsCustomName(t *testing.T) {
	p := New(Options{BaseURL: "http://unused", Token: "af_x"})
	if _, err := p.CreateInbox(context.Background(), provider.InboxOptions{Name: "x"}); err == nil {
		t.Fatal("expected error")
	}
}
