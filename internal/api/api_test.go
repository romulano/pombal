package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pombal/internal/core"
	"pombal/internal/provider"
	"pombal/internal/service"
	"pombal/internal/store"
)

type stubProvider struct{}

func (stubProvider) Name() string        { return "stub" }
func (stubProvider) Kind() provider.Kind { return provider.KindAPI }
func (stubProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomName: true}
}
func (stubProvider) CreateInbox(_ context.Context, o provider.InboxOptions) (*core.Inbox, error) {
	return &core.Inbox{Address: "x@stub.test", Credentials: map[string]string{"secret": "s3cr3t"}}, nil
}
func (stubProvider) ListMessages(context.Context, *core.Inbox) ([]core.MessageSummary, error) {
	return []core.MessageSummary{{ID: "m1", Subject: "Code", ReceivedAt: time.Now()}}, nil
}
func (stubProvider) GetMessage(_ context.Context, _ *core.Inbox, id string) (*core.Message, error) {
	if id != "m1" {
		return nil, core.ErrNotFound
	}
	return &core.Message{MessageSummary: core.MessageSummary{ID: "m1", Subject: "Code"}, Text: "code: 135790"}, nil
}
func (stubProvider) DeleteMessage(context.Context, *core.Inbox, string) error {
	return core.ErrNotSupported
}
func (stubProvider) DeleteInbox(context.Context, *core.Inbox) error { return nil }
func (stubProvider) Health(context.Context) error                   { return nil }

func newTestServer(t *testing.T) *httptest.Server {
	reg := provider.NewRegistry()
	reg.Register(stubProvider{})
	st := store.NewMemory()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := service.New(reg, st, service.Config{PollInterval: 10 * time.Millisecond}, log)
	srv := httptest.NewServer(New(svc, st, "k3y", time.Minute, log).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, method, url, body string, auth bool) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if auth {
		req.Header.Set("X-API-Key", "k3y")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestAPI(t *testing.T) {
	srv := newTestServer(t)

	if resp, _ := do(t, "GET", srv.URL+"/v1/providers", "", false); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", srv.URL+"/healthz", "", false); resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz must be public, got %d", resp.StatusCode)
	}

	resp, inbox := do(t, "POST", srv.URL+"/v1/inboxes", `{"provider":"stub"}`, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %v", resp.StatusCode, inbox)
	}
	if _, leaked := inbox["credentials"]; leaked {
		t.Fatal("credentials must never be exposed")
	}
	id := inbox["id"].(string)

	resp, list := do(t, "GET", srv.URL+"/v1/inboxes/"+id+"/messages", "", true)
	if resp.StatusCode != http.StatusOK || list["count"].(float64) != 1 {
		t.Fatalf("list: %d %v", resp.StatusCode, list)
	}

	resp, msg := do(t, "GET", srv.URL+"/v1/inboxes/"+id+"/messages/m1", "", true)
	if resp.StatusCode != http.StatusOK || msg["extracted"].(map[string]any)["otp"] != "135790" {
		t.Fatalf("get: %d %v", resp.StatusCode, msg)
	}

	if resp, _ := do(t, "GET", srv.URL+"/v1/inboxes/"+id+"/wait?timeout=2s&subject=code", "", true); resp.StatusCode != http.StatusOK {
		t.Fatalf("wait: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", srv.URL+"/v1/inboxes/"+id+"/wait?timeout=100ms&subject=nope", "", true); resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("wait timeout: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "DELETE", srv.URL+"/v1/inboxes/"+id+"/messages/m1", "", true); resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("delete msg: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", srv.URL+"/v1/inboxes", `{"provider":"nope"}`, true); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown provider: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "POST", srv.URL+"/v1/inboxes", `{"bogus":1}`, true); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "DELETE", srv.URL+"/v1/inboxes/"+id, "", true); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp, _ := do(t, "GET", srv.URL+"/v1/inboxes/"+id, "", true); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("after delete: %d", resp.StatusCode)
	}
}

func TestStream(t *testing.T) {
	srv := newTestServer(t)
	_, inbox := do(t, "POST", srv.URL+"/v1/inboxes", `{}`, true)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/inboxes/"+inbox["id"].(string)+"/stream", nil)
	req.Header.Set("X-API-Key", "k3y")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4096)
	var got string
	for !strings.Contains(got, "event: message") {
		n, err := resp.Body.Read(buf)
		if err != nil {
			t.Fatalf("stream ended: %v (got %q)", err, got)
		}
		got += string(buf[:n])
	}
	if !strings.Contains(got, `"id":"m1"`) {
		t.Fatalf("unexpected stream %q", got)
	}
}
