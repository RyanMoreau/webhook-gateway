package notify

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ryanmoreau/webhook-gateway/internal/config"
)

// fakeSMTP accepts mail and hands each message to the channel.
func fakeSMTP(t *testing.T) (host, port string, got chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	got = make(chan string, 10)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				say := func(s string) { _, _ = conn.Write([]byte(s + "\r\n")) }
				say("220 test")
				r, data, body := bufio.NewReader(conn), false, ""
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch {
					case data && line == ".\r\n":
						data = false
						got <- body
						say("250 ok")
					case data:
						body += line
					case strings.HasPrefix(line, "DATA"):
						data = true
						say("354 go")
					case strings.HasPrefix(line, "QUIT"):
						say("221 bye")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	host, port, _ = net.SplitHostPort(ln.Addr().String())
	return host, port, got
}

func hubHandler(t *testing.T, url, host, port, fallback string) *Handler {
	t.Helper()
	h, err := NewHandler(config.NotifyConfig{
		Providers: map[string]config.ProviderConfig{
			"hub":   {Type: "http", Header: "X-Key", TokenEnv: "T", Token: "secret"},
			"email": {Type: "smtp", Host: host, Port: port, From: "Ops <ops@example.com>"},
		},
		Channels: map[string]config.ChannelConfig{
			"alerts": {Provider: "hub", Target: url, Fallback: fallback},
			"quiet":  {Provider: "hub", Target: url},
			"email":  {Provider: "email", Target: "owner@example.com"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func post(h *Handler, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/notify", strings.NewReader(body)))
	return w
}

func TestHTTPProviderPassesTheWholeMessage(t *testing.T) {
	var got map[string]string
	var key string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		key = r.Header.Get("X-Key")
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	host, port, mails := fakeSMTP(t)
	w := post(hubHandler(t, srv.URL, host, port, "email"), `{"channel":"alerts","level":"log","text":"<b>Hi</b>","parse_mode":"HTML"}`)
	if w.Code != http.StatusOK || key != "secret" {
		t.Fatalf("code %d key %q", w.Code, key)
	}
	if got["channel"] != "alerts" || got["level"] != "log" || got["text"] != "<b>Hi</b>" || got["id"] == "" {
		t.Fatalf("%v", got)
	}
	if len(mails) != 0 {
		t.Fatal("a delivered message was also emailed")
	}
}

func TestFallbackEmailsWhatTheHubCantTake(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer srv.Close()
	host, port, mails := fakeSMTP(t)
	h := hubHandler(t, srv.URL, host, port, "email")

	w := post(h, `{"channel":"alerts","text":"<b>Site &amp; API down</b>\r\nBcc: x@example.com\nfor 3 min"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code %d %s", w.Code, w.Body)
	}
	head, body, _ := strings.Cut(<-mails, "\r\n\r\n")
	if !strings.Contains(head, "Subject: Site & API down\r\n") || strings.Contains(head, "Bcc:") {
		t.Fatalf("headers:\n%s", head)
	}
	text, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimSpace(body), "\r\n", ""))
	if err != nil || !strings.Contains(string(text), "for 3 min") || strings.Contains(string(text), "<b>") {
		t.Fatalf("%v %q", err, text)
	}

	// Without a fallback the caller is told.
	if w := post(h, `{"channel":"quiet","text":"x"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("code %d", w.Code)
	}
	if len(mails) != 0 {
		t.Fatal("a channel without a fallback was emailed")
	}
}

func TestBothDownIsAnError(t *testing.T) {
	h := hubHandler(t, "http://127.0.0.1:1", "127.0.0.1", "1", "email")
	if w := post(h, `{"channel":"alerts","text":"x"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("code %d", w.Code)
	}
}

func TestBadFallbacksAreRefused(t *testing.T) {
	for name, channels := range map[string]map[string]config.ChannelConfig{
		"unknown": {"a": {Provider: "hub", Target: "u", Fallback: "nope"}},
		"itself":  {"a": {Provider: "hub", Target: "u", Fallback: "a"}},
		"chain":   {"a": {Provider: "hub", Target: "u", Fallback: "b"}, "b": {Provider: "hub", Target: "u", Fallback: "c"}, "c": {Provider: "hub", Target: "u"}},
	} {
		if _, err := NewHandler(config.NotifyConfig{
			Providers: map[string]config.ProviderConfig{"hub": {Type: "http"}}, Channels: channels,
		}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestProvidersWithoutCredentialsAreOff(t *testing.T) {
	h, err := NewHandler(config.NotifyConfig{
		Providers: map[string]config.ProviderConfig{
			"telegram": {Type: "telegram"}, "hub": {Type: "http", TokenEnv: "T"}, "email": {Type: "smtp"},
		},
		Channels: map[string]config.ChannelConfig{
			"a": {Provider: "telegram", Target: "1"}, "b": {Provider: "hub", Target: "u"}, "c": {Provider: "email"},
		},
	})
	if err != nil || h != nil {
		t.Fatalf("%v %v", h, err)
	}
}
