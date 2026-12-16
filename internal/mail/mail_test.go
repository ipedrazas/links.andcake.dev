package mail

import (
	"encoding/json"
	"io"
	"mime/quotedprintable"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"strings"
	"testing"
	"time"
)

func TestNewChoosesASender(t *testing.T) {
	for name, c := range map[string]struct {
		config Config
		ok     bool
	}{
		"resend":         {Config{From: "App <app@example.com>", ResendAPIKey: "key"}, true},
		"smtp":           {Config{From: "app@example.com", SMTPAddr: "localhost:1025"}, true},
		"neither":        {Config{From: "app@example.com"}, false},
		"both":           {Config{From: "app@example.com", ResendAPIKey: "key", SMTPAddr: "localhost:1025"}, false},
		"no sender":      {Config{ResendAPIKey: "key"}, false},
		"unusable from":  {Config{From: "not an address", ResendAPIKey: "key"}, false},
		"from with name": {Config{From: "Snapshot & Comment <links@example.com>", SMTPAddr: "x:25"}, true},
	} {
		_, err := New(c.config)
		if (err == nil) != c.ok {
			t.Errorf("%s: error %v, want ok=%v", name, err, c.ok)
		}
	}
}

func TestResendRequest(t *testing.T) {
	var got struct {
		From, Subject, Text string
		To                  []string
	}
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = io.WriteString(w, `{"id":"1"}`)
	}))
	defer server.Close()

	sender := &resend{apiKey: "secret", from: "App <app@example.com>", endpoint: server.URL, client: server.Client()}
	message := Message{To: "ana@example.com", Subject: "Hello", Text: "A link"}
	if err := sender.Send(t.Context(), message); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if auth != "Bearer secret" {
		t.Errorf("Authorization = %q", auth)
	}
	if got.From != "App <app@example.com>" || len(got.To) != 1 || got.To[0] != "ana@example.com" ||
		got.Subject != "Hello" || got.Text != "A link" {
		t.Errorf("request = %+v", got)
	}
}

func TestResendFailureIsAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"domain not verified"}`, http.StatusForbidden)
	}))
	defer server.Close()

	sender := &resend{apiKey: "k", from: "a@example.com", endpoint: server.URL, client: server.Client()}
	err := sender.Send(t.Context(), Message{To: "b@example.com"})
	if err == nil || !strings.Contains(err.Error(), "domain not verified") {
		t.Errorf("error = %v, want Resend's reason", err)
	}
}

func TestCompose(t *testing.T) {
	from := &netmail.Address{Name: "Snapshot & Comment", Address: "links@example.com"}
	text := "Hello,\n\nhttps://app.example/auth/verify?token=abc=def\n\nBye — Ünïcode"
	data, err := compose(from, Message{To: "ana@example.com", Subject: "Sign in — now", Text: text}, time.Unix(0, 0))
	if err != nil {
		t.Fatalf("compose: %v", err)
	}

	parsed, err := netmail.ReadMessage(strings.NewReader(string(data)))
	if err != nil {
		t.Fatalf("the message does not parse: %v\n%s", err, data)
	}
	if got := parsed.Header.Get("To"); got != "<ana@example.com>" {
		t.Errorf("To = %q", got)
	}
	sender, err := parsed.Header.AddressList("From")
	if err != nil || len(sender) != 1 || sender[0].Address != "links@example.com" || sender[0].Name != "Snapshot & Comment" {
		t.Errorf("From = %v (%v)", sender, err)
	}
	if !strings.HasSuffix(parsed.Header.Get("Message-ID"), "@example.com>") {
		t.Errorf("Message-ID = %q", parsed.Header.Get("Message-ID"))
	}
	body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(string(body), "\r\n", "\n"); got != text {
		t.Errorf("body = %q, want %q", got, text)
	}
}

func TestComposeRefusesHeaderInjection(t *testing.T) {
	from := &netmail.Address{Address: "links@example.com"}
	for _, message := range []Message{
		{To: "ana@example.com\r\nBcc: eve@example.com", Subject: "Hi"},
		{To: "ana@example.com", Subject: "Hi\nBcc: eve@example.com"},
	} {
		if _, err := compose(from, message, time.Now()); err == nil {
			t.Errorf("composed a message with a line break in a header: %+v", message)
		}
	}
}
