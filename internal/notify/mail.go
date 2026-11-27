// Package notify sends alert emails (e.g. through Mailcow) over SMTP.
package notify

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/smtp"
	"strings"
	"time"
)

type Notifier interface {
	Notify(ctx context.Context, subject, body string)
}

// Log only writes alerts to the log; used when SMTP is not configured.
type Log struct{ L *slog.Logger }

func (n Log) Notify(_ context.Context, subject, body string) {
	n.L.Warn("alert", "subject", subject, "body", body)
}

type SMTP struct {
	Host, User, Pass, From, To string
	Port                       int
	L                          *slog.Logger
}

func (m SMTP) Notify(ctx context.Context, subject, body string) {
	if err := m.send(subject, body); err != nil {
		m.L.Error("alert email failed", "err", err, "subject", subject)
		return
	}
	m.L.Info("alert email sent", "subject", subject)
}

func (m SMTP) send(subject, body string) error {
	addr := net.JoinHostPort(m.Host, fmt.Sprint(m.Port))
	msg := strings.Join([]string{
		"From: " + m.From,
		"To: " + m.To,
		"Subject: [LinkedIn bot] " + sanitizeHeader(subject),
		"Date: " + time.Now().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"",
		body,
	}, "\r\n")

	var c *smtp.Client
	var err error
	if m.Port == 465 { // implicit TLS
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, "tcp", addr, &tls.Config{ServerName: m.Host})
		if err != nil {
			return err
		}
		c, err = smtp.NewClient(conn, m.Host)
		if err != nil {
			return err
		}
	} else {
		conn, err := net.DialTimeout("tcp", addr, 20*time.Second)
		if err != nil {
			return err
		}
		if c, err = smtp.NewClient(conn, m.Host); err != nil {
			return err
		}
		if ok, _ := c.Extension("STARTTLS"); !ok {
			c.Close()
			return fmt.Errorf("smtp: %s does not offer STARTTLS; refusing to send credentials in clear text", m.Host)
		}
		if err = c.StartTLS(&tls.Config{ServerName: m.Host}); err != nil {
			c.Close()
			return err
		}
	}
	defer c.Close()
	if m.User != "" {
		if err = c.Auth(smtp.PlainAuth("", m.User, m.Pass, m.Host)); err != nil {
			return err
		}
	}
	if err = c.Mail(m.From); err != nil {
		return err
	}
	if err = c.Rcpt(m.To); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write([]byte(msg)); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func sanitizeHeader(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}
