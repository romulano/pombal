package mailtm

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
)

func newFake(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var tokenCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /domains", func(w http.ResponseWriter, r *http.Request) {
		// Hydra format, as returned without Accept: application/json
		w.Write([]byte(`{"hydra:member":[{"domain":"euploading.com","isActive":true,"isPrivate":false}]}`))
	})
	mux.HandleFunc("POST /accounts", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		if strings.HasPrefix(body["address"], "taken@") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write([]byte(`{"detail":"address: This value is already used."}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"id": "acc1", "address": body["address"]})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		n := tokenCalls.Add(1)
		json.NewEncoder(w).Encode(map[string]string{"token": "jwt" + string(rune('0'+n)), "id": "acc1"})
	})
	mux.HandleFunc("GET /messages", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer jwt1" {
			w.WriteHeader(http.StatusUnauthorized) // force a re-login
			return
		}
		w.Write([]byte(`[{"id":"m1","from":{"address":"a@x.com","name":"A"},"to":[{"address":"me@euploading.com","name":""}],
			"subject":"Hello","intro":"hi","hasAttachments":false,"createdAt":"2026-12-19T01:14:13+00:00"}]`))
	})
	mux.HandleFunc("GET /messages/m1", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"m1","from":{"address":"a@x.com","name":"A"},"to":[],"subject":"Hello",
			"text":"Your code is 123456","html":["<p>Your code is 123456</p>"],"createdAt":"2026-12-19T01:14:13+00:00",
			"hasAttachments":true,"attachments":[{"filename":"a.pdf","contentType":"application/pdf","size":10,"downloadUrl":"/messages/m1/attachment/a1"}]}`))
	})
	mux.HandleFunc("DELETE /messages/m1", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &tokenCalls
}

func TestMailtmFlow(t *testing.T) {
	srv, tokenCalls := newFake(t)
	p := New(srv.URL, httpx.New(httpx.Options{}))
	ctx := context.Background()

	in, err := p.CreateInbox(ctx, provider.InboxOptions{Name: "Me"})
	if err != nil {
		t.Fatal(err)
	}
	if in.Address != "me@euploading.com" || in.Credentials["token"] != "jwt1" {
		t.Fatalf("unexpected inbox %+v", in)
	}

	msgs, err := p.ListMessages(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Subject != "Hello" || msgs[0].From.Name != "A" {
		t.Fatalf("unexpected messages %+v", msgs)
	}
	if tokenCalls.Load() != 2 || in.Credentials["token"] != "jwt2" {
		t.Fatalf("expected re-login after 401, token calls=%d token=%s", tokenCalls.Load(), in.Credentials["token"])
	}

	msg, err := p.GetMessage(ctx, in, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if msg.Text != "Your code is 123456" || len(msg.Attachments) != 1 || !strings.HasPrefix(msg.Attachments[0].DownloadURL, srv.URL) {
		t.Fatalf("unexpected message %+v", msg)
	}
	if err := p.DeleteMessage(ctx, in, "m1"); err != nil {
		t.Fatal(err)
	}
}

func TestMailtmTakenAddress(t *testing.T) {
	srv, _ := newFake(t)
	p := New(srv.URL, httpx.New(httpx.Options{}))
	_, err := p.CreateInbox(context.Background(), provider.InboxOptions{Name: "taken"})
	if err == nil || !strings.Contains(err.Error(), "invalid input") {
		t.Fatalf("expected invalid input error, got %v", err)
	}
}
