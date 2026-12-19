// Package guerrilla integrates https://www.guerrillamail.com through its JSON
// API (https://www.guerrillamail.com/GuerrillaMailAPI.html). Sessions are kept
// by sid_token; addresses last 60 minutes.
package guerrilla

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"pombal/internal/core"
	"pombal/internal/extract"
	"pombal/internal/httpx"
	"pombal/internal/provider"
)

const (
	Name            = "guerrilla"
	DefaultEndpoint = "https://api.guerrillamail.com/ajax.php"
	addressLifetime = 60 * time.Minute
)

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type Provider struct {
	endpoint string
	http     *httpx.Client
}

func New(endpoint string, client *httpx.Client) *Provider {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	if client == nil {
		client = httpx.New(httpx.Options{RatePerSecond: 2, Burst: 3})
	}
	return &Provider{endpoint: endpoint, http: client}
}

func (p *Provider) Name() string        { return Name }
func (p *Provider) Kind() provider.Kind { return provider.KindAPI }
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomName: true, DeleteMessage: true, DeleteInbox: true}
}

// flex accepts JSON strings and numbers (the API mixes both for ids/timestamps).
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*f = flex(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		*f = flex(n.String())
		return nil
	}
	*f = ""
	return nil
}

type session struct {
	EmailAddr      string `json:"email_addr"`
	EmailTimestamp flex   `json:"email_timestamp"`
	SidToken       string `json:"sid_token"`
}

type mail struct {
	MailID        flex   `json:"mail_id"`
	MailFrom      string `json:"mail_from"`
	MailSubject   string `json:"mail_subject"`
	MailExcerpt   string `json:"mail_excerpt"`
	MailTimestamp flex   `json:"mail_timestamp"`
	MailBody      string `json:"mail_body"`
	ContentType   string `json:"content_type"`
	Att           flex   `json:"att"`
}

func (p *Provider) call(ctx context.Context, fn string, params url.Values, out any) error {
	if params == nil {
		params = url.Values{}
	}
	params.Set("f", fn)
	return p.http.Do(ctx, httpx.Request{Method: http.MethodGet, URL: p.endpoint + "?" + params.Encode()}, out)
}

func (p *Provider) newSession(ctx context.Context) (*session, error) {
	var s session
	err := p.call(ctx, "get_email_address", url.Values{"ip": {"127.0.0.1"}, "agent": {"pombal"}, "lang": {"en"}}, &s)
	if err != nil {
		return nil, err
	}
	if s.SidToken == "" || s.EmailAddr == "" {
		return nil, fmt.Errorf("%w: guerrilla returned no session", core.ErrUnavailable)
	}
	return &s, nil
}

func (p *Provider) Health(ctx context.Context) error {
	_, err := p.newSession(ctx)
	return err
}

func (p *Provider) CreateInbox(ctx context.Context, opts provider.InboxOptions) (*core.Inbox, error) {
	s, err := p.newSession(ctx)
	if err != nil {
		return nil, err
	}
	if name := strings.ToLower(opts.Name); name != "" {
		if !validName.MatchString(name) {
			return nil, fmt.Errorf("%w: invalid guerrilla name %q", core.ErrInvalidInput, name)
		}
		if s, err = p.setUser(ctx, s.SidToken, name); err != nil {
			return nil, err
		}
	}
	in := &core.Inbox{
		Provider:    Name,
		Address:     s.EmailAddr,
		Credentials: map[string]string{"sid_token": s.SidToken},
	}
	exp := time.Now().Add(addressLifetime).UTC()
	in.ExpiresAt = &exp
	return in, nil
}

func (p *Provider) setUser(ctx context.Context, sid, user string) (*session, error) {
	var s session
	err := p.call(ctx, "set_email_user", url.Values{"email_user": {user}, "lang": {"en"}, "sid_token": {sid}}, &s)
	if err != nil {
		return nil, err
	}
	if s.EmailAddr == "" {
		return nil, fmt.Errorf("%w: guerrilla did not accept name %q", core.ErrInvalidInput, user)
	}
	if s.SidToken == "" {
		s.SidToken = sid
	}
	return &s, nil
}

func (p *Provider) ListMessages(ctx context.Context, in *core.Inbox) ([]core.MessageSummary, error) {
	return p.list(ctx, in, true)
}

func (p *Provider) list(ctx context.Context, in *core.Inbox, retry bool) ([]core.MessageSummary, error) {
	var out struct {
		List     []mail `json:"list"`
		Email    string `json:"email"`
		SidToken string `json:"sid_token"`
	}
	err := p.call(ctx, "get_email_list", url.Values{"offset": {"0"}, "sid_token": {in.Credentials["sid_token"]}}, &out)
	if err != nil {
		return nil, err
	}
	if out.SidToken != "" {
		in.Credentials["sid_token"] = out.SidToken
	}
	// The session expired and Guerrilla handed out a new random address:
	// switch back to ours (mail is kept for an hour).
	if out.Email != "" && !sameLocal(out.Email, in.Address) {
		if !retry {
			return nil, core.ErrInboxExpired
		}
		local := strings.SplitN(in.Address, "@", 2)[0]
		s, err := p.setUser(ctx, in.Credentials["sid_token"], local)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", core.ErrInboxExpired, err)
		}
		in.Credentials["sid_token"] = s.SidToken
		return p.list(ctx, in, false)
	}
	res := make([]core.MessageSummary, 0, len(out.List))
	for _, m := range out.List {
		if isWelcome(m) {
			continue
		}
		res = append(res, m.summary(in.Address))
	}
	return res, nil
}

func (p *Provider) GetMessage(ctx context.Context, in *core.Inbox, id string) (*core.Message, error) {
	var raw json.RawMessage
	err := p.call(ctx, "fetch_email", url.Values{"email_id": {id}, "sid_token": {in.Credentials["sid_token"]}}, &raw)
	if err != nil {
		return nil, err
	}
	var m mail
	if err := json.Unmarshal(raw, &m); err != nil || m.MailID == "" {
		return nil, core.ErrNotFound
	}
	msg := &core.Message{MessageSummary: m.summary(in.Address)}
	if strings.Contains(strings.ToLower(m.ContentType), "html") {
		msg.HTML = m.MailBody
	} else {
		msg.Text = extract.HTMLToText(m.MailBody)
	}
	return msg, nil
}

func (p *Provider) DeleteMessage(ctx context.Context, in *core.Inbox, id string) error {
	var out struct {
		DeletedIDs []flex `json:"deleted_ids"`
	}
	err := p.call(ctx, "del_email", url.Values{"email_ids[]": {id}, "sid_token": {in.Credentials["sid_token"]}}, &out)
	if err != nil {
		return err
	}
	for _, d := range out.DeletedIDs {
		if string(d) == id {
			return nil
		}
	}
	return core.ErrNotFound
}

func (p *Provider) DeleteInbox(ctx context.Context, in *core.Inbox) error {
	return p.call(ctx, "forget_me", url.Values{"email_addr": {in.Address}, "sid_token": {in.Credentials["sid_token"]}}, nil)
}

func (m mail) summary(to string) core.MessageSummary {
	s := core.MessageSummary{
		ID:             string(m.MailID),
		From:           core.Address{Address: m.MailFrom},
		To:             []core.Address{{Address: to}},
		Subject:        m.MailSubject,
		Intro:          strings.TrimSpace(m.MailExcerpt),
		HasAttachments: m.Att != "" && m.Att != "0",
	}
	if ts, err := strconv.ParseInt(string(m.MailTimestamp), 10, 64); err == nil && ts > 0 {
		s.ReceivedAt = time.Unix(ts, 0).UTC()
	}
	return s
}

func isWelcome(m mail) bool {
	return strings.EqualFold(m.MailFrom, "no-reply@guerrillamail.com") &&
		strings.HasPrefix(m.MailSubject, "Welcome to Guerrilla Mail")
}

func sameLocal(a, b string) bool {
	la := strings.SplitN(strings.ToLower(a), "@", 2)[0]
	lb := strings.SplitN(strings.ToLower(b), "@", 2)[0]
	return la == lb
}
