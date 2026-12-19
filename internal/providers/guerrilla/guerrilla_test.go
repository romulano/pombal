package guerrilla

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"pombal/internal/httpx"
	"pombal/internal/provider"
)

func TestGuerrillaFlow(t *testing.T) {
	expired := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("f") {
		case "get_email_address":
			w.Write([]byte(`{"email_addr":"vdwf@guerrillamailblock.com","email_timestamp":1797642809,"alias":"x","sid_token":"sid1"}`))
		case "set_email_user":
			expired = false
			w.Write([]byte(`{"email_addr":"` + q.Get("email_user") + `@guerrillamailblock.com","email_timestamp":"1797642809","sid_token":"sid2"}`))
		case "get_email_list":
			if expired {
				w.Write([]byte(`{"list":[],"email":"random@guerrillamailblock.com","sid_token":"sid3"}`))
				return
			}
			w.Write([]byte(`{"list":[
				{"mail_from":"no-reply@guerrillamail.com","mail_timestamp":0,"mail_subject":"Welcome to Guerrilla Mail","mail_excerpt":"Dear","mail_id":1,"att":0},
				{"mail_from":"shop@example.com","mail_timestamp":"1797642900","mail_subject":"Code","mail_excerpt":"Your code 555111","mail_id":"42","att":"0"}
			],"email":"meu@guerrillamailblock.com","sid_token":"sid2"}`))
		case "fetch_email":
			w.Write([]byte(`{"mail_from":"shop@example.com","mail_timestamp":"1797642900","mail_subject":"Code","mail_id":"42",
				"content_type":"text","mail_body":"<pre>Your code is 555111 &amp; thanks</pre>","att":"0"}`))
		case "del_email":
			w.Write([]byte(`{"deleted_ids":["42"]}`))
		case "forget_me":
			w.Write([]byte(`true`))
		}
	}))
	defer srv.Close()

	p := New(srv.URL, httpx.New(httpx.Options{}))
	ctx := context.Background()
	in, err := p.CreateInbox(ctx, provider.InboxOptions{Name: "meu"})
	if err != nil {
		t.Fatal(err)
	}
	if in.Address != "meu@guerrillamailblock.com" || in.Credentials["sid_token"] != "sid2" || in.ExpiresAt == nil {
		t.Fatalf("unexpected inbox %+v", in)
	}
	msgs, err := p.ListMessages(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].ID != "42" || msgs[0].ReceivedAt.IsZero() {
		t.Fatalf("welcome mail must be filtered, got %+v", msgs)
	}
	msg, err := p.GetMessage(ctx, in, "42")
	if err != nil {
		t.Fatal(err)
	}
	if msg.Text != "Your code is 555111 & thanks" {
		t.Fatalf("unexpected text %q", msg.Text)
	}
	if err := p.DeleteMessage(ctx, in, "42"); err != nil {
		t.Fatal(err)
	}

	// Session expiry: Guerrilla hands out a random address; we must switch back.
	expired = true
	msgs, err = p.ListMessages(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || in.Credentials["sid_token"] != "sid2" {
		t.Fatalf("expected recovery, got %+v creds=%v", msgs, in.Credentials)
	}
	if err := p.DeleteInbox(ctx, in); err != nil {
		t.Fatal(err)
	}
}
