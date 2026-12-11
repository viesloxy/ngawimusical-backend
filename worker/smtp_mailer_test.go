package worker

import (
	"errors"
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
