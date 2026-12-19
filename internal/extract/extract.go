// Package extract finds one-time codes, confirmation links and password reset
// links in an e-mail body.
package extract

import (
	"html"
	"regexp"
	"strings"

	"pombal/internal/core"
)

var (
	hrefRe    = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
	urlRe     = regexp.MustCompile(`https?://[^\s<>"'()\[\]]+`)
	tagRe     = regexp.MustCompile(`(?s)<[^>]+>`)
	styleRe   = regexp.MustCompile(`(?is)<(style|script|head)[^>]*>.*?</(style|script|head)>`)
	spaceRe   = regexp.MustCompile(`[ \t\f\v]+`)
	keywordRe = regexp.MustCompile(`(?i)(c[oó]digo|code|otp|pin|token|verifica|verification|confirma|confirmation|senha tempor|one[- ]time|passcode|security|seguran)`)
	codeRe    = regexp.MustCompile(`\b([A-Z0-9]{3,4}[- ][A-Z0-9]{3,4}|\d{4,8}|[A-Z0-9]{6,8})\b`)
	sixDigit  = regexp.MustCompile(`\b\d{6}\b`)
	blockRe   = regexp.MustCompile(`(?i)<br\s*/?>|</p>|</div>|</tr>|</li>|</h[1-6]>`)

	confirmWords = []string{"confirm", "verif", "activat", "ativa", "valida", "magic", "signin", "sign-in", "sign_in", "login", "auth", "welcome", "onboard"}
	resetWords   = []string{"reset", "password", "senha", "recover", "recupera", "forgot", "esqueci"}
	ignoreWords  = []string{"unsubscribe", "descadastr", "optout", "opt-out", "privacy", "privacidade", "terms", "termos", "facebook.com", "twitter.com", "instagram.com", "linkedin.com", "youtube.com", ".png", ".jpg", ".gif", ".css"}
)

// From analyses the text and HTML bodies of a message.
func From(subject, text, htmlBody string) *core.Extracted {
	plain := text
	if strings.TrimSpace(plain) == "" && htmlBody != "" {
		plain = HTMLToText(htmlBody)
	}
	ex := &core.Extracted{
		OTP:   findOTP(subject + "\n" + plain),
		Links: collectLinks(plain, htmlBody),
	}
	for _, l := range ex.Links {
		lower := strings.ToLower(l)
		if ex.ResetLink == "" && containsAny(lower, resetWords) {
			ex.ResetLink = l
			continue
		}
		if ex.ConfirmLink == "" && containsAny(lower, confirmWords) {
			ex.ConfirmLink = l
		}
	}
	if ex.OTP == "" && ex.ConfirmLink == "" && ex.ResetLink == "" && len(ex.Links) == 0 {
		return nil
	}
	return ex
}

// Merge keeps provider-supplied values and fills the gaps with ours.
func Merge(provider, ours *core.Extracted) *core.Extracted {
	if provider == nil {
		return ours
	}
	if ours == nil {
		return provider
	}
	out := *provider
	if out.OTP == "" {
		out.OTP = ours.OTP
	}
	if out.ConfirmLink == "" {
		out.ConfirmLink = ours.ConfirmLink
	}
	if out.ResetLink == "" {
		out.ResetLink = ours.ResetLink
	}
	if len(out.Links) == 0 {
		out.Links = ours.Links
	}
	return &out
}

func HTMLToText(h string) string {
	s := styleRe.ReplaceAllString(h, " ")
	s = blockRe.ReplaceAllString(s, "\n")
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = spaceRe.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	out := lines[:0]
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			out = append(out, t)
		}
	}
	return strings.Join(out, "\n")
}

func findOTP(text string) string {
	text = urlRe.ReplaceAllString(text, " ")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if !keywordRe.MatchString(line) {
			continue
		}
		window := line
		if i+1 < len(lines) {
			window += "\n" + lines[i+1]
		}
		if i+2 < len(lines) {
			window += "\n" + lines[i+2]
		}
		for _, m := range codeRe.FindAllString(window, -1) {
			if looksLikeCode(m) {
				return m
			}
		}
	}
	if m := sixDigit.FindString(text); m != "" {
		return m
	}
	return ""
}

func looksLikeCode(s string) bool {
	hasDigit := false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			hasDigit = true
			break
		}
	}
	if !hasDigit {
		return false
	}
	if len(s) == 4 && (strings.HasPrefix(s, "19") || strings.HasPrefix(s, "20")) {
		return false
	}
	return true
}

func collectLinks(text, htmlBody string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(u string) {
		u = strings.TrimRight(html.UnescapeString(strings.TrimSpace(u)), ".,;:!?")
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return
		}
		if seen[u] || containsAny(strings.ToLower(u), ignoreWords) {
			return
		}
		seen[u] = true
		out = append(out, u)
	}
	for _, m := range hrefRe.FindAllStringSubmatch(htmlBody, -1) {
		add(m[1])
	}
	for _, m := range urlRe.FindAllString(text, -1) {
		add(m)
	}
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}
