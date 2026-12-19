// Package maildrop integrates https://maildrop.cc through its public GraphQL
// API (https://docs.maildrop.cc). Mailboxes are public and created implicitly.
package maildrop

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"pombal/internal/core"
	"pombal/internal/gql"
	"pombal/internal/httpx"
	"pombal/internal/mimeparse"
	"pombal/internal/provider"
)

const (
	Name            = "maildrop"
	DefaultEndpoint = "https://api.maildrop.cc/graphql"
	Domain          = "maildrop.cc"
)

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}$`)

type Provider struct {
	gql *gql.Client
}

func New(endpoint string, client *httpx.Client) *Provider {
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	if client == nil {
		// Documented limit: 50 queries per 10 s; docs advise 1-2 QPS.
		client = httpx.New(httpx.Options{RatePerSecond: 2, Burst: 4})
	}
	return &Provider{gql: &gql.Client{
		HTTP:     client,
		Endpoint: func() (string, http.Header, error) { return endpoint, nil, nil },
	}}
}

func (p *Provider) Name() string        { return Name }
func (p *Provider) Kind() provider.Kind { return provider.KindAPI }
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomName: true, DeleteMessage: true, PublicInbox: true}
}

type gqlMessage struct {
	ID         string `json:"id"`
	MailFrom   string `json:"mailfrom"`
	HeaderFrom string `json:"headerfrom"`
	Subject    string `json:"subject"`
	Date       string `json:"date"`
	Data       string `json:"data"`
	HTML       string `json:"html"`
}

func (p *Provider) Health(ctx context.Context) error {
	var out struct {
		Ping string `json:"ping"`
	}
	return p.gql.Query(ctx, `query { ping(message: "pombal") }`, nil, &out)
}

func (p *Provider) CreateInbox(ctx context.Context, opts provider.InboxOptions) (*core.Inbox, error) {
	name := strings.ToLower(opts.Name)
	if name == "" {
		name = core.RandomLocalPart(16)
	}
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("%w: invalid maildrop mailbox name %q", core.ErrInvalidInput, name)
	}
	return &core.Inbox{
		Provider:    Name,
		Address:     name + "@" + Domain,
		PublicInbox: true,
		Credentials: map[string]string{"mailbox": name},
	}, nil
}

func (p *Provider) ListMessages(ctx context.Context, in *core.Inbox) ([]core.MessageSummary, error) {
	var out struct {
		Inbox []gqlMessage `json:"inbox"`
	}
	err := p.gql.Query(ctx,
		`query($mailbox: String!) { inbox(mailbox: $mailbox) { id headerfrom mailfrom subject date } }`,
		map[string]any{"mailbox": mailbox(in)}, &out)
	if err != nil {
		return nil, err
	}
	res := make([]core.MessageSummary, 0, len(out.Inbox))
	for _, m := range out.Inbox {
		res = append(res, m.summary())
	}
	return res, nil
}

func (p *Provider) GetMessage(ctx context.Context, in *core.Inbox, id string) (*core.Message, error) {
	var out struct {
		Message *gqlMessage `json:"message"`
	}
	err := p.gql.Query(ctx,
		`query($mailbox: String!, $id: String!) { message(mailbox: $mailbox, id: $id) { id headerfrom mailfrom subject date data html } }`,
		map[string]any{"mailbox": mailbox(in), "id": id}, &out)
	if err != nil {
		return nil, err
	}
	if out.Message == nil || out.Message.ID == "" {
		return nil, core.ErrNotFound
	}
	m := out.Message
	msg := &core.Message{MessageSummary: m.summary(), HTML: m.HTML}
	if parsed, err := mimeparse.Parse(m.Data); err == nil {
		msg.Text = parsed.Text
		if msg.HTML == "" {
			msg.HTML = parsed.HTML
		}
		msg.To = parsed.To
		msg.Attachments = parsed.Attachments
		msg.HasAttachments = len(parsed.Attachments) > 0
		if msg.From.Name == "" && parsed.From.Name != "" {
			msg.From = parsed.From
		}
	}
	return msg, nil
}

func (p *Provider) DeleteMessage(ctx context.Context, in *core.Inbox, id string) error {
	var out struct {
		Delete bool `json:"delete"`
	}
	err := p.gql.Query(ctx,
		`mutation($mailbox: String!, $id: String!) { delete(mailbox: $mailbox, id: $id) }`,
		map[string]any{"mailbox": mailbox(in), "id": id}, &out)
	if err != nil {
		return err
	}
	if !out.Delete {
		return core.ErrNotFound
	}
	return nil
}

func (p *Provider) DeleteInbox(ctx context.Context, in *core.Inbox) error {
	return nil
}

func mailbox(in *core.Inbox) string {
	if m := in.Credentials["mailbox"]; m != "" {
		return m
	}
	return strings.SplitN(in.Address, "@", 2)[0]
}

func (m gqlMessage) summary() core.MessageSummary {
	from := core.Address{Address: m.MailFrom}
	if hf := strings.TrimSpace(m.HeaderFrom); hf != "" {
		from = parseFrom(hf, m.MailFrom)
	}
	return core.MessageSummary{
		ID:         m.ID,
		From:       from,
		Subject:    m.Subject,
		ReceivedAt: parseDate(m.Date),
	}
}

var fromRe = regexp.MustCompile(`^\s*"?([^"<]*?)"?\s*<([^>]+)>\s*$`)

func parseFrom(header, fallback string) core.Address {
	if m := fromRe.FindStringSubmatch(header); m != nil {
		return core.Address{Name: strings.TrimSpace(m[1]), Address: strings.TrimSpace(m[2])}
	}
	if strings.Contains(header, "@") {
		return core.Address{Address: header}
	}
	return core.Address{Name: header, Address: fallback}
}

func parseDate(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z", "2006-01-02 15:04:05", time.RFC1123Z} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
