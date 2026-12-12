package alert

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// EmailConfig sends alerts by email, through an SMTP server or Resend.
type EmailConfig struct {
	Provider string      `json:"provider"` // smtp, resend
	From     string      `json:"from"`     // "Passify <alerts@example.com>"
	To       []string    `json:"to"`
	SMTP     *SMTPConfig `json:"smtp,omitempty"`
	// ResendAPIKey is a Resend API key (re_…) allowed to send from From's domain.
	ResendAPIKey string `json:"resendApiKey,omitempty"`
}

// SMTPConfig is an SMTP server to send through.
type SMTPConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	// Security: "starttls" (usually port 587), "tls" (implicit TLS, 465),
	// or "none" (a relay on this machine or a private network).
	Security string `json:"security"`
}

// prepare checks c; blank secrets keep old's.
func (c *EmailConfig) prepare(old *EmailConfig) error {
	c.From = strings.TrimSpace(c.From)
	var to []string
	for _, t := range c.To {
		for _, p := range strings.FieldsFunc(t, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
			if p = strings.TrimSpace(p); p != "" {
				to = append(to, p)
			}
		}
	}
	c.To = to
	if !validAddress(c.From) {
		return fmt.Errorf("from: %q is not an email address", c.From)
	}
	if len(c.To) == 0 {
		return errors.New("add at least one recipient")
	}
	for _, t := range c.To {
		if !validAddress(t) {
			return fmt.Errorf("to: %q is not an email address", t)
		}
	}
	switch c.Provider {
	case "smtp":
		c.ResendAPIKey = ""
		s := c.SMTP
		if s == nil {
			return errors.New("set the SMTP server")
		}
		s.Host = strings.TrimSpace(s.Host)
		s.Username = strings.TrimSpace(s.Username)
		if s.Host == "" || strings.ContainsAny(s.Host, " /:") {
			return fmt.Errorf("%q is not a host name", s.Host)
		}
		if s.Security == "" {
			s.Security = "starttls"
		}
		if s.Security != "starttls" && s.Security != "tls" && s.Security != "none" {
			return errors.New(`security must be "starttls", "tls" or "none"`)
		}
		if s.Port == 0 {
			s.Port = map[string]int{"starttls": 587, "tls": 465, "none": 25}[s.Security]
		}
		if s.Port < 1 || s.Port > 65535 {
			return errors.New("port must be 1–65535")
		}
		if s.Password == "" && old != nil && old.SMTP != nil && old.SMTP.Host == s.Host && old.SMTP.Username == s.Username {
			s.Password = old.SMTP.Password
		}
	case "resend":
		c.SMTP = nil
		c.ResendAPIKey = strings.TrimSpace(c.ResendAPIKey)
		if c.ResendAPIKey == "" && old != nil {
			c.ResendAPIKey = old.ResendAPIKey
		}
		if c.ResendAPIKey == "" {
			return errors.New("set the Resend API key")
		}
	default:
		return errors.New(`provider must be "smtp" or "resend"`)
	}
	return nil
}

func subjectOf(a Alert) string {
	name := a.Instance
	if name == "" {
		name = "Passify"
	}
	return "[" + name + "] " + a.Title
}

// instanceLabel names the sender in the footer: "Passify", or "Ops (Passify)".
func instanceLabel(a Alert) string {
	if a.Instance == "" || a.Instance == "Passify" {
		return "Passify"
	}
	return a.Instance + " (Passify)"
}

func textOf(a Alert) string {
	s := a.Message
	if a.Link != "" {
		s += "\n\n" + a.Link
	}
	return s + "\n\n-- \nSent by " + instanceLabel(a) + ". Change where alerts go in Settings → Notifications.\n"
}

func (n *Notifier) email(ctx context.Context, c EmailConfig, a Alert) error {
	if c.Provider == "resend" {
		return n.resend(ctx, c, a)
	}
	return sendSMTP(ctx, *c.SMTP, c.From, c.To, message(c.From, c.To, subjectOf(a), textOf(a)))
}

// resend sends through Resend's API: POST /emails.
func (n *Notifier) resend(ctx context.Context, c EmailConfig, a Alert) error {
	b, _ := json.Marshal(map[string]any{"from": c.From, "to": c.To, "subject": subjectOf(a), "text": textOf(a)})
	req, err := http.NewRequestWithContext(ctx, "POST", n.resendURL, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.ResendAPIKey)
	req.Header.Set("Content-Type", "application/json")
	_, err = n.do(req)
	return err
}

// message builds a plain-text UTF-8 email.
func message(from string, to []string, subject, body string) []byte {
	var b bytes.Buffer
	id := make([]byte, 12)
	_, _ = rand.Read(id)
	domain := "passify"
	if a, err := mail.ParseAddress(from); err == nil {
		if _, d, ok := strings.Cut(a.Address, "@"); ok {
			domain = d
		}
	}
	h := func(k, v string) { b.WriteString(k + ": " + v + "\r\n") }
	h("From", from)
	h("To", strings.Join(to, ", "))
	h("Subject", mime.QEncoding.Encode("utf-8", subject))
	h("Date", time.Now().Format(time.RFC1123Z))
	h("Message-ID", "<"+hex.EncodeToString(id)+"@"+domain+">")
	h("MIME-Version", "1.0")
	h("Content-Type", `text/plain; charset="utf-8"`)
	h("Content-Transfer-Encoding", "base64")
	h("Auto-Submitted", "auto-generated")
	b.WriteString("\r\n")
	enc := base64.StdEncoding.EncodeToString([]byte(strings.ReplaceAll(body, "\n", "\r\n")))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.Bytes()
}

// sendSMTP delivers msg through s.
func sendSMTP(ctx context.Context, s SMTPConfig, from string, to []string, msg []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	addr := net.JoinHostPort(s.Host, strconv.Itoa(s.Port))
	tlsCfg := &tls.Config{ServerName: s.Host, MinVersion: tls.VersionTLS12}
	var conn net.Conn
	var err error
	if s.Security == "tls" {
		conn, err = (&tls.Dialer{Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c, err := smtp.NewClient(conn, s.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if err := c.Hello("passify"); err != nil {
		return err
	}
	if s.Security == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errors.New("the server does not offer STARTTLS; use security \"tls\" or \"none\"")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return fmt.Errorf("starttls: %w", err)
		}
	}
	if s.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("the server does not accept a username and password")
		}
		// PlainAuth refuses to send the password unencrypted, except to
		// localhost.
		if err := c.Auth(smtp.PlainAuth("", s.Username, s.Password, s.Host)); err != nil {
			return fmt.Errorf("sign-in: %w", err)
		}
	}
	envFrom := from
	if a, err := mail.ParseAddress(from); err == nil {
		envFrom = a.Address
	}
	if err := c.Mail(envFrom); err != nil {
		return err
	}
	for _, t := range to {
		addr := t
		if a, err := mail.ParseAddress(t); err == nil {
			addr = a.Address
		}
		if err := c.Rcpt(addr); err != nil {
			return fmt.Errorf("%s: %w", addr, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}
