package mimeparse

import (
	"strings"
	"testing"
)

func TestParseMultipart(t *testing.T) {
	raw := "From: =?UTF-8?Q?Jo=C3=A3o?= <joao@example.com>\n" +
		"To: a@maildrop.cc, b@maildrop.cc\n" +
		"Subject: =?UTF-8?B?Q8OzZGlnbw==?=\n" +
		"MIME-Version: 1.0\n" +
		"Content-Type: multipart/mixed; boundary=OUT\n\n" +
		"--OUT\nContent-Type: multipart/alternative; boundary=IN\n\n" +
		"--IN\nContent-Type: text/plain; charset=utf-8\nContent-Transfer-Encoding: quoted-printable\n\nC=C3=B3digo: 777888\n" +
		"--IN\nContent-Type: text/html; charset=utf-8\nContent-Transfer-Encoding: base64\n\nPGI+Nzc3ODg4PC9iPg==\n" +
		"--IN--\n" +
		"--OUT\nContent-Type: application/pdf; name=\"nota.pdf\"\nContent-Disposition: attachment; filename=\"nota.pdf\"\nContent-Transfer-Encoding: base64\n\nJVBERi0x\n" +
		"--OUT--\n"
	p, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject != "Código" || p.From.Name != "João" || len(p.To) != 2 {
		t.Fatalf("headers: %+v", p)
	}
	if strings.TrimSpace(p.Text) != "Código: 777888" {
		t.Fatalf("text = %q", p.Text)
	}
	if p.HTML != "<b>777888</b>" {
		t.Fatalf("html = %q", p.HTML)
	}
	if len(p.Attachments) != 1 || p.Attachments[0].Name != "nota.pdf" || p.Attachments[0].Size != 6 {
		t.Fatalf("attachments = %+v", p.Attachments)
	}
}
