// Package mimeparse extracts the text and HTML bodies and attachment metadata
// from a raw RFC 5322 / MIME message.
package mimeparse

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"

	"pombal/internal/core"
)

type Parsed struct {
	From        core.Address
	To          []core.Address
	Subject     string
	Text        string
	HTML        string
	Attachments []core.Attachment
}

var wordDecoder = &mime.WordDecoder{}

func Parse(raw string) (*Parsed, error) {
	msg, err := mail.ReadMessage(strings.NewReader(normalizeNewlines(raw)))
	if err != nil {
		return nil, err
	}
	p := &Parsed{Subject: decodeHeader(msg.Header.Get("Subject"))}
	if from, err := mail.ParseAddress(msg.Header.Get("From")); err == nil {
		p.From = core.Address{Name: from.Name, Address: from.Address}
	} else {
		p.From = core.Address{Address: msg.Header.Get("From")}
	}
	if to, err := msg.Header.AddressList("To"); err == nil {
		for _, a := range to {
			p.To = append(p.To, core.Address{Name: a.Name, Address: a.Address})
		}
	}
	walk(p, msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Header.Get("Content-Disposition"), msg.Body, 0)
	return p, nil
}

func walk(p *Parsed, contentType, encoding, disposition string, body io.Reader, depth int) {
	if depth > 10 {
		return
	}
	if contentType == "" {
		contentType = "text/plain; charset=utf-8"
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = "text/plain"
	}

	if strings.HasPrefix(mediaType, "multipart/") {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			part, err := mr.NextRawPart()
			if err != nil {
				return
			}
			walk(p, part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), part.Header.Get("Content-Disposition"), part, depth+1)
		}
	}

	data, _ := io.ReadAll(io.LimitReader(decodeTransfer(body, encoding), 20<<20))
	dispType, dispParams, _ := mime.ParseMediaType(disposition)
	filename := dispParams["filename"]
	if filename == "" {
		filename = params["name"]
	}

	isAttachment := dispType == "attachment" || (filename != "" && !strings.HasPrefix(mediaType, "text/"))
	if isAttachment {
		p.Attachments = append(p.Attachments, core.Attachment{
			Name:        decodeHeader(filename),
			ContentType: mediaType,
			Size:        int64(len(data)),
		})
		return
	}
	switch mediaType {
	case "text/plain":
		if p.Text == "" {
			p.Text = string(data)
		}
	case "text/html":
		if p.HTML == "" {
			p.HTML = string(data)
		}
	}
}

func decodeTransfer(r io.Reader, encoding string) io.Reader {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &stripWhitespace{r: r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	}
	return r
}

type stripWhitespace struct{ r io.Reader }

func (s *stripWhitespace) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	out := p[:0]
	for _, b := range p[:n] {
		if b != '\r' && b != '\n' && b != ' ' && b != '\t' {
			out = append(out, b)
		}
	}
	return len(out), err
}

func decodeHeader(v string) string {
	if d, err := wordDecoder.DecodeHeader(v); err == nil {
		return d
	}
	return v
}

func normalizeNewlines(s string) string {
	if strings.Contains(s, "\r\n") {
		return s
	}
	return string(bytes.ReplaceAll([]byte(s), []byte("\n"), []byte("\r\n")))
}
