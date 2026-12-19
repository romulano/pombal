package extract

import "testing"

func TestFrom(t *testing.T) {
	cases := []struct {
		name, subject, text, html string
		otp, confirm, reset       string
	}{
		{
			name: "pt-br code", subject: "Seu código de verificação",
			text: "Olá!\nSeu código de verificação é:\n 482913 \nEle expira em 10 minutos.", otp: "482913",
		},
		{
			name: "code in subject", subject: "123456 is your Example code", text: "Thanks", otp: "123456",
		},
		{
			name: "dashed code", subject: "Sign in", text: "Use this code to sign in: TJL-T1C", otp: "TJL-T1C",
		},
		{
			name: "year is not a code", subject: "Newsletter", text: "Copyright 2026 Example. Code of conduct applies.", otp: "",
		},
		{
			name:    "confirm link from html",
			subject: "Confirm your e-mail",
			html: `<p>Welcome!</p><a href="https://example.com/unsubscribe?u=1">unsubscribe</a>
				<a href="https://example.com/account/verify?token=abc&amp;u=1">Verify</a>`,
			confirm: "https://example.com/account/verify?token=abc&u=1",
		},
		{
			name:    "reset link from text",
			subject: "Redefinir senha",
			text:    "Para redefinir clique: https://example.com/password/reset/XYZ.",
			reset:   "https://example.com/password/reset/XYZ",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ex := From(c.subject, c.text, c.html)
			var otp, confirm, reset string
			if ex != nil {
				otp, confirm, reset = ex.OTP, ex.ConfirmLink, ex.ResetLink
			}
			if otp != c.otp {
				t.Errorf("otp = %q, want %q", otp, c.otp)
			}
			if confirm != c.confirm {
				t.Errorf("confirm = %q, want %q", confirm, c.confirm)
			}
			if reset != c.reset {
				t.Errorf("reset = %q, want %q", reset, c.reset)
			}
		})
	}
}

func TestHTMLToText(t *testing.T) {
	got := HTMLToText(`<html><head><style>p{}</style></head><body><p>Olá &amp; bem-vindo</p><div>linha 2</div></body></html>`)
	if got != "Olá & bem-vindo\nlinha 2" {
		t.Fatalf("got %q", got)
	}
}
