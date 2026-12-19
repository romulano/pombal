// Package mailtm integrates https://mail.tm through its public REST API
// (https://docs.mail.tm). No API key; each inbox is an account with a JWT.
package mailtm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"pombal/internal/core"
	"pombal/internal/httpx"
	"pombal/internal/provider"
)

const (
	Name           = "mailtm"
	DefaultBaseURL = "https://api.mail.tm"
	domainsTTL     = 10 * time.Minute
)

type Provider struct {
	base string
	http *httpx.Client

	mu          sync.Mutex
	domains     []string
	domainsTime time.Time
}

func New(baseURL string, client *httpx.Client) *Provider {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if client == nil {
		client = httpx.New(httpx.Options{RatePerSecond: 6, Burst: 8})
	}
	return &Provider{base: strings.TrimRight(baseURL, "/"), http: client}
}

func (p *Provider) Name() string        { return Name }
func (p *Provider) Kind() provider.Kind { return provider.KindAPI }
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomName: true, DeleteMessage: true, DeleteInbox: true}
}

type domain struct {
	Domain    string `json:"domain"`
	IsActive  bool   `json:"isActive"`
	IsPrivate bool   `json:"isPrivate"`
}

type participant struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

type message struct {
	ID             string        `json:"id"`
	From           participant   `json:"from"`
	To             []participant `json:"to"`
	Subject        string        `json:"subject"`
	Intro          string        `json:"intro"`
	HasAttachments bool          `json:"hasAttachments"`
	CreatedAt      time.Time     `json:"createdAt"`
	Text           string        `json:"text"`
	HTML           []string      `json:"html"`
	Attachments    []struct {
		Filename    string `json:"filename"`
		ContentType string `json:"contentType"`
		Size        int64  `json:"size"`
		DownloadURL string `json:"downloadUrl"`
	} `json:"attachments"`
}

// decodeCollection accepts both a plain JSON array (Accept: application/json)
// and a Hydra collection ({"hydra:member": [...]}).
func decodeCollection[T any](raw []byte) ([]T, error) {
	raw = bytes.TrimSpace(raw)
	var items []T
	if len(raw) > 0 && raw[0] == '[' {
		err := json.Unmarshal(raw, &items)
		return items, err
	}
	var hydra struct {
		Member []T `json:"hydra:member"`
	}
	err := json.Unmarshal(raw, &hydra)
	return hydra.Member, err
}

func (p *Provider) activeDomains(ctx context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.domains) > 0 && time.Since(p.domainsTime) < domainsTTL {
		return p.domains, nil
	}
	raw, err := p.http.DoRaw(ctx, httpx.Request{Method: http.MethodGet, URL: p.base + "/domains"})
	if err != nil {
		return nil, err
	}
	list, err := decodeCollection[domain](raw)
	if err != nil {
		return nil, fmt.Errorf("mailtm domains: %w", err)
	}
	var out []string
	for _, d := range list {
		if d.IsActive && !d.IsPrivate {
			out = append(out, d.Domain)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: mailtm has no active domains", core.ErrUnavailable)
	}
	p.domains, p.domainsTime = out, time.Now()
	return out, nil
}

func (p *Provider) Health(ctx context.Context) error {
	_, err := p.activeDomains(ctx)
	return err
}

func (p *Provider) CreateInbox(ctx context.Context, opts provider.InboxOptions) (*core.Inbox, error) {
	domains, err := p.activeDomains(ctx)
	if err != nil {
		return nil, err
	}
	local := strings.ToLower(opts.Name)
	if local == "" {
		local = core.RandomLocalPart(12)
	}
	address := local + "@" + domains[0]
	password := core.NewID()

	var acc struct {
		ID      string `json:"id"`
		Address string `json:"address"`
	}
	err = p.http.Do(ctx, httpx.Request{
		Method: http.MethodPost,
		URL:    p.base + "/accounts",
		JSON:   map[string]string{"address": address, "password": password},
	}, &acc)
	if err != nil {
		if s := httpx.StatusOf(err); s == http.StatusUnprocessableEntity || s == http.StatusBadRequest {
			return nil, fmt.Errorf("%w: mailtm rejected address %s: %v", core.ErrInvalidInput, address, err)
		}
		return nil, err
	}

	in := &core.Inbox{
		Provider: Name,
		Address:  acc.Address,
		Credentials: map[string]string{
			"account_id": acc.ID,
			"password":   password,
		},
	}
	if err := p.login(ctx, in); err != nil {
		return nil, err
	}
	return in, nil
}

func (p *Provider) login(ctx context.Context, in *core.Inbox) error {
	var tok struct {
		Token string `json:"token"`
		ID    string `json:"id"`
	}
	err := p.http.Do(ctx, httpx.Request{
		Method: http.MethodPost,
		URL:    p.base + "/token",
		JSON:   map[string]string{"address": in.Address, "password": in.Credentials["password"]},
	}, &tok)
	if err != nil {
		if httpx.StatusOf(err) == http.StatusUnauthorized {
			return fmt.Errorf("%w: mailtm account no longer valid", core.ErrInboxExpired)
		}
		return err
	}
	in.Credentials["token"] = tok.Token
	if tok.ID != "" {
		in.Credentials["account_id"] = tok.ID
	}
	return nil
}

// authed performs a request with the inbox JWT, logging in again once on 401.
func (p *Provider) authed(ctx context.Context, in *core.Inbox, method, path string) ([]byte, error) {
	if in.Credentials["token"] == "" {
		if err := p.login(ctx, in); err != nil {
			return nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		raw, err := p.http.DoRaw(ctx, httpx.Request{
			Method: method,
			URL:    p.base + path,
			Header: http.Header{"Authorization": {"Bearer " + in.Credentials["token"]}},
		})
		if err == nil || attempt > 0 || httpx.StatusOf(err) != http.StatusUnauthorized {
			return raw, err
		}
		if err := p.login(ctx, in); err != nil {
			return nil, err
		}
	}
}

func (p *Provider) ListMessages(ctx context.Context, in *core.Inbox) ([]core.MessageSummary, error) {
	raw, err := p.authed(ctx, in, http.MethodGet, "/messages?page=1")
	if err != nil {
		return nil, err
	}
	list, err := decodeCollection[message](raw)
	if err != nil {
		return nil, fmt.Errorf("mailtm messages: %w", err)
	}
	out := make([]core.MessageSummary, 0, len(list))
	for _, m := range list {
		out = append(out, m.summary())
	}
	return out, nil
}

func (p *Provider) GetMessage(ctx context.Context, in *core.Inbox, id string) (*core.Message, error) {
	raw, err := p.authed(ctx, in, http.MethodGet, "/messages/"+url.PathEscape(id))
	if err != nil {
		return nil, err
	}
	var m message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("mailtm message: %w", err)
	}
	msg := &core.Message{
		MessageSummary: m.summary(),
		Text:           m.Text,
		HTML:           strings.Join(m.HTML, "\n"),
	}
	for _, a := range m.Attachments {
		dl := a.DownloadURL
		if strings.HasPrefix(dl, "/") {
			dl = p.base + dl
		}
		msg.Attachments = append(msg.Attachments, core.Attachment{
			Name: a.Filename, ContentType: a.ContentType, Size: a.Size, DownloadURL: dl,
		})
	}
	return msg, nil
}

func (p *Provider) DeleteMessage(ctx context.Context, in *core.Inbox, id string) error {
	_, err := p.authed(ctx, in, http.MethodDelete, "/messages/"+url.PathEscape(id))
	return err
}

func (p *Provider) DeleteInbox(ctx context.Context, in *core.Inbox) error {
	id := in.Credentials["account_id"]
	if id == "" {
		return nil
	}
	_, err := p.authed(ctx, in, http.MethodDelete, "/accounts/"+url.PathEscape(id))
	if errors.Is(err, core.ErrNotFound) || errors.Is(err, core.ErrInboxExpired) {
		return nil
	}
	return err
}

func (m message) summary() core.MessageSummary {
	s := core.MessageSummary{
		ID:             m.ID,
		From:           core.Address{Name: m.From.Name, Address: m.From.Address},
		Subject:        m.Subject,
		Intro:          m.Intro,
		ReceivedAt:     m.CreatedAt,
		HasAttachments: m.HasAttachments,
	}
	for _, t := range m.To {
		s.To = append(s.To, core.Address{Name: t.Name, Address: t.Address})
	}
	return s
}
