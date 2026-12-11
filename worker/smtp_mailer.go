package worker

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// SMTPMailer mengirim email lewat SMTP biasa. Untuk pengembangan, arahkan ke Mailpit (docker compose).
// Implementasi model.NotificationProvider.
type SMTPMailer struct {
	addr     string
	from     string
	username string
	password string
	// requireTLS menolak mengirim bila server tidak menawarkan STARTTLS, agar token dan password tidak lewat jalur polos.
	requireTLS bool
	timeout    time.Duration
}

// NewSMTPMailer membuat mailer. TLS wajib bila requireTLS atau kredensial diisi; selain itu STARTTLS dipakai bila tersedia.
func NewSMTPMailer(addr, from, username, password string, requireTLS bool) *SMTPMailer {
	return &SMTPMailer{addr: addr, from: from, username: username, password: password,
		requireTLS: requireTLS || username != "", timeout: 10 * time.Second}
}

// SendEmail memakai idempotencyKey sebagai Message-ID agar kiriman ulang mudah dikenali.
// SMTP tidak punya deduplikasi, jadi kiriman ulang tetap mungkin menghasilkan dua email.
func (m *SMTPMailer) SendEmail(idempotencyKey, to, subject, body string) (string, error) {
	msg, msgID, err := buildMessage(m.from, to, subject, body, idempotencyKey, time.Now())
	if err != nil {
		return "", err
	}

	conn, err := net.DialTimeout("tcp", m.addr, m.timeout)
	if err != nil {
		return "", fmt.Errorf("sambung smtp: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(m.timeout))
	host, _, _ := net.SplitHostPort(m.addr)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return "", fmt.Errorf("sapa smtp: %w", err)
	}
	defer c.Close()

	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			return "", fmt.Errorf("starttls: %w", err)
		}
	} else if m.requireTLS {
		return "", errTLSRequired
	}
	if m.username != "" {
		if err := c.Auth(smtp.PlainAuth("", m.username, m.password, host)); err != nil {
			return "", fmt.Errorf("auth smtp: %w", err)
		}
	}
	if err := c.Mail(m.from); err != nil {
		return "", fmt.Errorf("mail from: %w", err)
	}
	if err := c.Rcpt(to); err != nil {
		return "", fmt.Errorf("rcpt to: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return "", fmt.Errorf("data: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return "", fmt.Errorf("tulis pesan: %w", err)
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("akhiri pesan: %w", err)
	}
	return msgID, c.Quit()
}

var (
	errHeaderInjection = errors.New("header email memuat baris baru")
	errTLSRequired     = errors.New("server smtp tidak menawarkan STARTTLS, padahal TLS diwajibkan")
)

// buildMessage menyusun pesan teks UTF-8. Nilai header yang memuat CR atau LF ditolak agar tidak bisa menyisipkan header lain.
func buildMessage(from, to, subject, body, key string, now time.Time) ([]byte, string, error) {
	for _, v := range []string{from, to, subject, key} {
		if strings.ContainsAny(v, "\r\n") {
			return nil, "", errHeaderInjection
		}
	}
	domain := "ngawimusical.local"
	if _, d, ok := strings.Cut(from, "@"); ok {
		domain = d
	}
	msgID := "<" + key + "@" + domain + ">"

	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: %s\r\n", from, to, subject, now.Format(time.RFC1123Z), msgID)
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	b.WriteString(strings.ReplaceAll(body, "\n", "\r\n"))
	return []byte(b.String()), msgID, nil
}
