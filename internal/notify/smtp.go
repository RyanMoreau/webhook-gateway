package notify

import (
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"html"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"regexp"
	"strings"
	"time"
)

var _ Provider = (*SMTPProvider)(nil)

// SMTPProvider sends each message as a plain-text email. The channel's target
// is the address to send to.
type SMTPProvider struct {
	host, port, user, password, from string
	timeout                          time.Duration
}

// NewSMTPProvider creates an email provider. Returns nil if host or from is empty.
func NewSMTPProvider(host, port, user, password, from string) (*SMTPProvider, error) {
	if host == "" || from == "" {
		return nil, nil
	}
	if port == "" {
		port = "587"
	}
	if _, err := mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("from address: %w", err)
	}
	return &SMTPProvider{host, port, user, password, from, 5 * time.Second}, nil
}

var (
	breakTag = regexp.MustCompile(`(?i)<br\s*/?>`)
	anyTag   = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)
)

func plainText(text, parseMode string) string {
	if parseMode == "" || strings.EqualFold(parseMode, "HTML") {
		text = anyTag.ReplaceAllString(breakTag.ReplaceAllString(text, "\n"), "")
		return strings.TrimSpace(html.UnescapeString(text))
	}
	return strings.TrimSpace(text)
}

func subjectOf(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	first = strings.Join(strings.Fields(first), " ")
	if r := []rune(first); len(r) > 120 {
		first = string(r[:119]) + "…"
	}
	if first == "" {
		return "Notification"
	}
	return first
}

// Send emails the text; its first line is the subject.
func (p *SMTPProvider) Send(target, text, parseMode string) (*SendResult, error) {
	to, err := mail.ParseAddress(target)
	if err != nil {
		return nil, fmt.Errorf("target address: %w", err)
	}
	from, err := mail.ParseAddress(p.from)
	if err != nil {
		return nil, fmt.Errorf("from address: %w", err)
	}
	body := plainText(text, parseMode)
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	var msg strings.Builder
	fmt.Fprintf(&msg, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\n",
		from.String(), to.String(), mime.QEncoding.Encode("utf-8", subjectOf(body)), time.Now().Format(time.RFC1123Z))
	msg.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n")
	for len(encoded) > 76 {
		msg.WriteString(encoded[:76] + "\r\n")
		encoded = encoded[76:]
	}
	msg.WriteString(encoded + "\r\n")
	if err := p.deliver(from.Address, to.Address, msg.String()); err != nil {
		return nil, fmt.Errorf("sending email: %w", err)
	}
	return &SendResult{}, nil
}

func (p *SMTPProvider) deliver(from, to, msg string) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(p.host, p.port), p.timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(p.timeout)); err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, p.host)
	if err != nil {
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: p.host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if p.user != "" {
		// PlainAuth refuses to send the password over an unencrypted connection.
		if err := c.Auth(smtp.PlainAuth("", p.user, p.password, p.host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The server has the message once Data is closed; a failed goodbye is not a failed send.
	_ = c.Quit()
	return nil
}

// SendPhoto emails the caption with a link to the photo.
func (p *SMTPProvider) SendPhoto(target, photo, caption, parseMode string) (*SendResult, error) {
	return p.Send(target, strings.TrimSpace(plainText(caption, parseMode)+"\n\n"+photo), "text")
}

// Edit is not supported: an email can't be changed once sent.
func (p *SMTPProvider) Edit(string, int, string, string) error { return ErrEditNotSupported }
