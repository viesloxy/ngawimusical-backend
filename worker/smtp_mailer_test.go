package worker

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestBuildMessageRejectsHeaderInjection(t *testing.T) {
	_, _, err := buildMessage("no-reply@uji.local", "a@example.com\r\nBcc: korban@example.com", "s", "b", "k", time.Now())
	if !errors.Is(err, errHeaderInjection) {
		t.Fatalf("err=%v; want errHeaderInjection", err)
	}

	msg, id, err := buildMessage("no-reply@uji.local", "a@example.com", "Halo", "baris1\nbaris2", "auth-mail:ev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if id != "<auth-mail:ev@uji.local>" || !strings.Contains(string(msg), "Message-ID: "+id+"\r\n") ||
		!strings.HasSuffix(string(msg), "\r\n\r\nbaris1\r\nbaris2") {
		t.Errorf("pesan tidak sesuai:\n%s", msg)
	}
}

// plainSMTPServer adalah server SMTP palsu yang tidak menawarkan STARTTLS. Berhenti saat tes selesai.
func plainSMTPServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				fmt.Fprint(conn, "220 uji\r\n")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch strings.ToUpper(strings.Fields(line + " x")[0]) {
					case "EHLO":
						fmt.Fprint(conn, "250-uji\r\n250 AUTH PLAIN\r\n")
					case "QUIT":
						fmt.Fprint(conn, "221 sampai jumpa\r\n")
						return
					default:
						fmt.Fprint(conn, "250 ok\r\n")
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

func TestSendEmailRefusesPlaintextWhenTLSIsRequired(t *testing.T) {
	addr := plainSMTPServer(t)
	for name, m := range map[string]*SMTPMailer{
		"production":       NewSMTPMailer(addr, "no-reply@uji.local", "", "", true),
		"kredensial diisi": NewSMTPMailer(addr, "no-reply@uji.local", "user", "rahasia", false),
	} {
		if _, err := m.SendEmail("k", "a@example.com", "s", "b"); !errors.Is(err, errTLSRequired) {
			t.Errorf("%s: err=%v; want errTLSRequired", name, err)
		}
	}
}
