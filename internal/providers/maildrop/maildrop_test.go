package maildrop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pombal/internal/httpx"
	"pombal/internal/provider"
)

const rawMail = "From: \"Shop\" <shop@example.com>\r\nTo: box@maildrop.cc\r\nSubject: Confirm\r\n" +
	"MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=XX\r\n\r\n" +
	"--XX\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nYour code: 987654\r\n" +
	"--XX\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Your code: <b>987654</b></p>\r\n--XX--\r\n"

func TestMaildropFlow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		switch {
		case strings.Contains(req.Query, "inbox("):
			if req.Variables["mailbox"] != "box" {
				t.Errorf("mailbox = %v", req.Variables["mailbox"])
			}
			w.Write([]byte(`{"data":{"inbox":[{"id":"abc","headerfrom":"\"Shop\" <shop@example.com>","mailfrom":"bounce@example.com","subject":"Confirm","date":"2026-12-19T01:20:00.000Z"}]}}`))
		case strings.Contains(req.Query, "message("):
			b, _ := json.Marshal(map[string]any{"data": map[string]any{"message": map[string]any{
				"id": "abc", "headerfrom": "\"Shop\" <shop@example.com>", "mailfrom": "bounce@example.com",
				"subject": "Confirm", "date": "2026-12-19T01:20:00.000Z", "data": rawMail, "html": "<p>Your code: <b>987654</b></p>",
			}}})
			w.Write(b)
		case strings.Contains(req.Query, "delete("):
			w.Write([]byte(`{"data":{"delete":true}}`))
		default:
			w.Write([]byte(`{"errors":[{"message":"unknown"}]}`))
		}
	}))
	defer srv.Close()

	p := New(srv.URL, httpx.New(httpx.Options{}))
	ctx := context.Background()
	in, err := p.CreateInbox(ctx, provider.InboxOptions{Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if in.Address != "box@maildrop.cc" || !in.PublicInbox {
		t.Fatalf("unexpected inbox %+v", in)
	}
	msgs, err := p.ListMessages(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].From.Address != "shop@example.com" || msgs[0].From.Name != "Shop" || msgs[0].ReceivedAt.IsZero() {
		t.Fatalf("unexpected list %+v", msgs)
	}
	msg, err := p.GetMessage(ctx, in, "abc")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.Text, "987654") || !strings.Contains(msg.HTML, "<b>987654</b>") {
		t.Fatalf("unexpected message %+v", msg)
	}
	if err := p.DeleteMessage(ctx, in, "abc"); err != nil {
		t.Fatal(err)
	}
}

func TestMaildropRejectsBadName(t *testing.T) {
	p := New("http://unused", nil)
	if _, err := p.CreateInbox(context.Background(), provider.InboxOptions{Name: "bad name!"}); err == nil {
		t.Fatal("expected error")
	}
}
