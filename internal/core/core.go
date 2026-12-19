package core

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"
)

var (
	ErrNotFound        = errors.New("not found")
	ErrNotSupported    = errors.New("operation not supported by provider")
	ErrUnavailable     = errors.New("provider unavailable")
	ErrRateLimited     = errors.New("provider rate limited")
	ErrInvalidInput    = errors.New("invalid input")
	ErrInboxExpired    = errors.New("inbox expired at provider")
	ErrNoProvider      = errors.New("no provider available")
	ErrUnknownProvider = errors.New("unknown provider")
)

type Inbox struct {
	ID          string            `json:"id"`
	Provider    string            `json:"provider"`
	Address     string            `json:"address"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   *time.Time        `json:"expires_at,omitempty"`
	PublicInbox bool              `json:"public_inbox"`
	Credentials map[string]string `json:"-"`
}

type Address struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

type MessageSummary struct {
	ID             string    `json:"id"`
	From           Address   `json:"from"`
	To             []Address `json:"to,omitempty"`
	Subject        string    `json:"subject"`
	Intro          string    `json:"intro,omitempty"`
	ReceivedAt     time.Time `json:"received_at"`
	HasAttachments bool      `json:"has_attachments"`
}

type Attachment struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	DownloadURL string `json:"download_url,omitempty"`
}

type Extracted struct {
	OTP          string   `json:"otp,omitempty"`
	ConfirmLink  string   `json:"confirm_link,omitempty"`
	ResetLink    string   `json:"reset_link,omitempty"`
	TempPassword string   `json:"temp_password,omitempty"`
	Links        []string `json:"links,omitempty"`
}

type Message struct {
	MessageSummary
	Text        string       `json:"text,omitempty"`
	HTML        string       `json:"html,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	Extracted   *Extracted   `json:"extracted,omitempty"`
}

func NewID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func RandomLocalPart(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	if b[0] >= '0' && b[0] <= '9' {
		b[0] = 'p'
	}
	return string(b)
}
