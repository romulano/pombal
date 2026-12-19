// Package dropmail integrates https://dropmail.me through its GraphQL API
// (https://dropmail.me/api/). It needs a free "af_" token: either a fixed one
// from configuration or one generated and renewed automatically.
package dropmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"pombal/internal/core"
	"pombal/internal/gql"
	"pombal/internal/httpx"
	"pombal/internal/provider"
)

const (
	Name           = "dropmail"
	DefaultBaseURL = "https://dropmail.me"

	settingToken    = "dropmail.token"
	tokenLifetime   = "1d"
	tokenValidFor   = 24 * time.Hour
	tokenRenewAfter = 20 * time.Hour
)

// Settings persists the generated token so the token identity (which owns the
// sessions) survives restarts.
type Settings interface {
	GetSetting(ctx context.Context, key string) (string, error)
	PutSetting(ctx context.Context, key, value string) error
}

type Provider struct {
	base     string
	http     *httpx.Client
	gql      *gql.Client
	settings Settings
	fixed    string

	mu       sync.Mutex
	token    string
	issuedAt time.Time
	loaded   bool // settings were read once; never reload an invalidated token
}

type Options struct {
	BaseURL  string
	Token    string // fixed af_ token; empty = generate automatically
	Settings Settings
	Client   *httpx.Client
}

func New(o Options) *Provider {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.Client == nil {
		o.Client = httpx.New(httpx.Options{RatePerSecond: 3, Burst: 5})
	}
	p := &Provider{
		base:     strings.TrimRight(o.BaseURL, "/"),
		http:     o.Client,
		settings: o.Settings,
		fixed:    strings.TrimSpace(o.Token),
	}
	p.gql = &gql.Client{HTTP: o.Client, Endpoint: p.endpoint}
	return p
}

func (p *Provider) Name() string        { return Name }
func (p *Provider) Kind() provider.Kind { return provider.KindAPI }
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{DeleteInbox: true, Extraction: true}
}

// ---- token management -------------------------------------------------------

type storedToken struct {
	Token    string    `json:"token"`
	IssuedAt time.Time `json:"issued_at"`
}

func (p *Provider) endpoint() (string, http.Header, error) {
	p.mu.Lock()
	tok := p.token
	p.mu.Unlock()
	if tok == "" {
		return "", nil, fmt.Errorf("%w: dropmail token not initialised", core.ErrUnavailable)
	}
	return p.base + "/api/graphql/-", http.Header{"Authorization": {"Bearer " + tok}}, nil
}

func (p *Provider) ensureToken(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.fixed != "" {
		p.token = p.fixed
		return nil
	}
	if !p.loaded && p.settings != nil {
		p.loaded = true
		if raw, err := p.settings.GetSetting(ctx, settingToken); err == nil && raw != "" {
			var st storedToken
			if json.Unmarshal([]byte(raw), &st) == nil && st.Token != "" {
				p.token, p.issuedAt = st.Token, st.IssuedAt
			}
		}
	}
	age := time.Since(p.issuedAt)
	switch {
	case p.token == "" || age >= tokenValidFor:
		return p.generateLocked(ctx)
	case age >= tokenRenewAfter:
		if err := p.renewLocked(ctx); err != nil {
			return p.generateLocked(ctx)
		}
	}
	return nil
}

func (p *Provider) generateLocked(ctx context.Context) error {
	var out struct {
		Token string `json:"token"`
		Error string `json:"error"`
	}
	err := p.http.Do(ctx, httpx.Request{
		Method: http.MethodPost,
		URL:    p.base + "/api/token/generate",
		JSON:   map[string]string{"type": "af", "lifetime": tokenLifetime},
	}, &out)
	if err != nil {
		if httpx.StatusOf(err) == http.StatusPaymentRequired {
			return fmt.Errorf("%w: dropmail asks for a captcha to issue a token; set DROPMAIL_TOKEN", core.ErrUnavailable)
		}
		return fmt.Errorf("dropmail generate token: %w", err)
	}
	if out.Token == "" {
		return fmt.Errorf("%w: dropmail returned no token (%s)", core.ErrUnavailable, out.Error)
	}
	return p.saveLocked(ctx, out.Token)
}

func (p *Provider) renewLocked(ctx context.Context) error {
	var out struct {
		Token string `json:"token"`
	}
	err := p.http.Do(ctx, httpx.Request{
		Method: http.MethodPost,
		URL:    p.base + "/api/token/renew",
		JSON:   map[string]string{"token": p.token, "lifetime": tokenLifetime},
	}, &out)
	if err != nil {
		return fmt.Errorf("dropmail renew token: %w", err)
	}
	if out.Token == "" {
		return errors.New("dropmail renew returned no token")
	}
	return p.saveLocked(ctx, out.Token)
}

func (p *Provider) saveLocked(ctx context.Context, token string) error {
	p.token, p.issuedAt = token, time.Now()
	if p.settings == nil {
		return nil
	}
	b, _ := json.Marshal(storedToken{Token: p.token, IssuedAt: p.issuedAt})
	return p.settings.PutSetting(ctx, settingToken, string(b))
}

func (p *Provider) invalidateToken() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fixed == "" {
		p.token, p.issuedAt = "", time.Time{}
	}
}

// query runs a GraphQL operation, regenerating an expired token once.
func (p *Provider) query(ctx context.Context, q string, vars map[string]any, out any) error {
	for attempt := 0; ; attempt++ {
		if err := p.ensureToken(ctx); err != nil {
			return err
		}
		err := p.gql.Query(ctx, q, vars, out)
		s := httpx.StatusOf(err)
		if attempt == 0 && (s == http.StatusUnauthorized || s == http.StatusForbidden) && p.fixed == "" {
			p.invalidateToken()
			continue
		}
		return err
	}
}

// ---- GraphQL model ---------------------------------------------------------

type timestamp struct{ time.Time }

func (t *timestamp) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil || s == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		parsed, err = time.Parse("2006-01-02T15:04:05.000-07:00", s)
	}
	if err == nil {
		t.Time = parsed
	}
	return nil
}

type gqlAddress struct {
	ID         string `json:"id"`
	Address    string `json:"address"`
	RestoreKey string `json:"restoreKey"`
}

type gqlSession struct {
	ID        string       `json:"id"`
	ExpiresAt timestamp    `json:"expiresAt"`
	Addresses []gqlAddress `json:"addresses"`
	Mails     []gqlMail    `json:"mails"`
}

type gqlMail struct {
	ID            string    `json:"id"`
	ReceivedAt    timestamp `json:"receivedAt"`
	FromAddr      string    `json:"fromAddr"`
	ToAddr        string    `json:"toAddr"`
	HeaderFrom    *string   `json:"headerFrom"`
	HeaderSubject *string   `json:"headerSubject"`
	Text          *string   `json:"text"`
	HTML          *string   `json:"html"`
	Attachments   []struct {
		Name        *string `json:"name"`
		Mime        string  `json:"mime"`
		RawSize     int64   `json:"rawSize"`
		DownloadURL string  `json:"downloadUrl"`
	} `json:"attachments"`
	Extracted *struct {
		Code         *string `json:"code"`
		ConfirmLink  *string `json:"confirmLink"`
		ResetLink    *string `json:"resetLink"`
		TempPassword *string `json:"tempPassword"`
	} `json:"extracted"`
}

const (
	sessionFields = `id expiresAt addresses { id address restoreKey }`
	summaryFields = `id receivedAt fromAddr toAddr headerFrom headerSubject attachments { name }`
	fullFields    = `id receivedAt fromAddr toAddr headerFrom headerSubject text html
		attachments { name mime rawSize downloadUrl }
		extracted { code confirmLink resetLink tempPassword }`
)

// ---- Provider methods ---------------------------------------------------------

func (p *Provider) Health(ctx context.Context) error {
	var out struct {
		Domains []struct {
			ID string `json:"id"`
		} `json:"domains"`
	}
	if err := p.query(ctx, `query { domains { id } }`, nil, &out); err != nil {
		return err
	}
	if len(out.Domains) == 0 {
		return fmt.Errorf("%w: dropmail has no domains", core.ErrUnavailable)
	}
	return nil
}

func (p *Provider) CreateInbox(ctx context.Context, opts provider.InboxOptions) (*core.Inbox, error) {
	if opts.Name != "" {
		return nil, fmt.Errorf("%w: dropmail does not allow choosing the address name", core.ErrNotSupported)
	}
	var out struct {
		IntroduceSession *gqlSession `json:"introduceSession"`
	}
	err := p.query(ctx,
		`mutation($input: IntroduceSessionInput) { introduceSession(input: $input) { `+sessionFields+` } }`,
		map[string]any{"input": map[string]any{"withAddress": true, "permanentDomainOnly": true}}, &out)
	if err != nil {
		return nil, err
	}
	s := out.IntroduceSession
	if s == nil || len(s.Addresses) == 0 {
		return nil, fmt.Errorf("%w: dropmail created no address", core.ErrUnavailable)
	}
	a := s.Addresses[0]
	in := &core.Inbox{
		Provider: Name,
		Address:  a.Address,
		Credentials: map[string]string{
			"session_id":  s.ID,
			"address_id":  a.ID,
			"restore_key": a.RestoreKey,
		},
	}
	setExpiry(in, s)
	return in, nil
}

func (p *Provider) session(ctx context.Context, in *core.Inbox, mailFields string) (*gqlSession, error) {
	var out struct {
		Session *gqlSession `json:"session"`
	}
	q := `query($id: ID!) { session(id: $id) { ` + sessionFields + ` mails { ` + mailFields + ` } } }`
	if err := p.query(ctx, q, map[string]any{"id": in.Credentials["session_id"]}, &out); err != nil {
		return nil, err
	}
	if out.Session != nil {
		setExpiry(in, out.Session)
		return out.Session, nil
	}
	if err := p.restore(ctx, in); err != nil {
		return nil, err
	}
	if err := p.query(ctx, q, map[string]any{"id": in.Credentials["session_id"]}, &out); err != nil {
		return nil, err
	}
	if out.Session == nil {
		return nil, core.ErrInboxExpired
	}
	setExpiry(in, out.Session)
	return out.Session, nil
}

// restore re-attaches the address to a fresh session after the old one expired.
func (p *Provider) restore(ctx context.Context, in *core.Inbox) error {
	if in.Credentials["restore_key"] == "" {
		return core.ErrInboxExpired
	}
	var created struct {
		IntroduceSession *gqlSession `json:"introduceSession"`
	}
	err := p.query(ctx,
		`mutation { introduceSession(input: {withAddress: false}) { `+sessionFields+` } }`, nil, &created)
	if err != nil {
		return err
	}
	if created.IntroduceSession == nil {
		return core.ErrInboxExpired
	}
	var restored struct {
		RestoreAddress *gqlAddress `json:"restoreAddress"`
	}
	err = p.query(ctx,
		`mutation($input: RestoreAddressInput!) { restoreAddress(input: $input) { id address restoreKey } }`,
		map[string]any{"input": map[string]any{
			"sessionId":   created.IntroduceSession.ID,
			"mailAddress": in.Address,
			"restoreKey":  in.Credentials["restore_key"],
		}}, &restored)
	if err != nil {
		return fmt.Errorf("%w: %v", core.ErrInboxExpired, err)
	}
	if restored.RestoreAddress == nil {
		return core.ErrInboxExpired
	}
	in.Credentials["session_id"] = created.IntroduceSession.ID
	in.Credentials["address_id"] = restored.RestoreAddress.ID
	if restored.RestoreAddress.RestoreKey != "" {
		in.Credentials["restore_key"] = restored.RestoreAddress.RestoreKey
	}
	return nil
}

func (p *Provider) ListMessages(ctx context.Context, in *core.Inbox) ([]core.MessageSummary, error) {
	s, err := p.session(ctx, in, summaryFields)
	if err != nil {
		return nil, err
	}
	out := make([]core.MessageSummary, 0, len(s.Mails))
	for _, m := range s.Mails {
		out = append(out, m.summary())
	}
	return out, nil
}

func (p *Provider) GetMessage(ctx context.Context, in *core.Inbox, id string) (*core.Message, error) {
	s, err := p.session(ctx, in, fullFields)
	if err != nil {
		return nil, err
	}
	for _, m := range s.Mails {
		if m.ID != id {
			continue
		}
		msg := &core.Message{MessageSummary: m.summary(), Text: deref(m.Text), HTML: deref(m.HTML)}
		for _, a := range m.Attachments {
			msg.Attachments = append(msg.Attachments, core.Attachment{
				Name: deref(a.Name), ContentType: a.Mime, Size: a.RawSize, DownloadURL: a.DownloadURL,
			})
		}
		if e := m.Extracted; e != nil {
			ex := &core.Extracted{
				OTP: deref(e.Code), ConfirmLink: deref(e.ConfirmLink),
				ResetLink: deref(e.ResetLink), TempPassword: deref(e.TempPassword),
			}
			if ex.OTP != "" || ex.ConfirmLink != "" || ex.ResetLink != "" || ex.TempPassword != "" {
				msg.Extracted = ex
			}
		}
		return msg, nil
	}
	return nil, core.ErrNotFound
}

func (p *Provider) DeleteMessage(ctx context.Context, in *core.Inbox, id string) error {
	return core.ErrNotSupported
}

func (p *Provider) DeleteInbox(ctx context.Context, in *core.Inbox) error {
	var out struct {
		DeleteAddress bool `json:"deleteAddress"`
	}
	return p.query(ctx,
		`mutation($input: DeleteAddressInput!) { deleteAddress(input: $input) }`,
		map[string]any{"input": map[string]any{"addressId": in.Credentials["address_id"]}}, &out)
}

func setExpiry(in *core.Inbox, s *gqlSession) {
	if !s.ExpiresAt.IsZero() {
		t := s.ExpiresAt.Time.UTC()
		in.ExpiresAt = &t
	}
}

func (m gqlMail) summary() core.MessageSummary {
	from := core.Address{Address: m.FromAddr}
	if hf := deref(m.HeaderFrom); hf != "" {
		if a, err := mail.ParseAddress(hf); err == nil {
			from = core.Address{Name: a.Name, Address: a.Address}
		}
	}
	s := core.MessageSummary{
		ID:             m.ID,
		From:           from,
		Subject:        deref(m.HeaderSubject),
		ReceivedAt:     m.ReceivedAt.Time,
		HasAttachments: len(m.Attachments) > 0,
	}
	if m.ToAddr != "" {
		s.To = []core.Address{{Address: m.ToAddr}}
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
