package notify

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// An alert that may have arrived isn't the same as one that surely didn't.
func TestUnconfirmed(t *testing.T) {
	soon := func() context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	gone := httptest.NewServer(nil)
	gone.Close()

	// A mail server that takes the message and never says so, and one that says nothing at all.
	mail := func(talk bool) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { conn.Close() })
			if !talk {
				return
			}
			_, _ = conn.Write([]byte("220 hello\r\n"))
			for lines := bufio.NewScanner(conn); lines.Scan(); {
				switch word, _, _ := strings.Cut(lines.Text(), " "); word {
				case "EHLO", "MAIL", "RCPT":
					_, _ = conn.Write([]byte("250 ok\r\n"))
				case "DATA":
					_, _ = conn.Write([]byte("354 go on\r\n"))
				}
			}
		}()
		return l.Addr().String()
	}
	email := func(addr string) *Email {
		return &Email{Addr: addr, Security: "none", From: "a@example.com", To: []string{"b@example.com"}, Attempts: 1}
	}
	for name, c := range map[string]struct {
		n    Notifier
		want bool
	}{
		"a webhook that doesn't answer":   {&Webhook{URL: slow.URL, Attempts: 1}, true},
		"a webhook that isn't there":      {&Webhook{URL: gone.URL, Attempts: 1}, false},
		"a mail server that took it":      {email(mail(true)), true},
		"a mail server that says nothing": {email(mail(false)), false},
	} {
		err := c.n.Notify(soon(), Alert{Kind: KindDown})
		var maybe Unconfirmed
		if err == nil || errors.As(err, &maybe) != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
}
