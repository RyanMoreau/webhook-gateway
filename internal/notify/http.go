package notify

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

var (
	_ Provider      = (*HTTPProvider)(nil)
	_ MessageSender = (*HTTPProvider)(nil)
)

// HTTPProvider hands each message to another service as JSON. The channel's
// target is the URL. Any 2xx answer means the service has taken it.
type HTTPProvider struct {
	header string
	token  string
	client *http.Client
}

// NewHTTPProvider creates a provider that posts JSON, with token in header.
func NewHTTPProvider(header, token string) *HTTPProvider {
	return &HTTPProvider{
		header: header,
		token:  token,
		// Short, so a fallback still fits inside the caller's own timeout.
		client: &http.Client{
			Timeout: 4 * time.Second,
			// A redirect would carry the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// SendMessage posts the whole message, its channel and level included.
func (p *HTTPProvider) SendMessage(target string, m Message) (*SendResult, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return nil, fmt.Errorf("message id: %w", err)
	}
	body, err := json.Marshal(struct {
		ID string `json:"id"`
		Message
	}{hex.EncodeToString(id), m})
	if err != nil {
		return nil, fmt.Errorf("marshaling message: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if p.token != "" {
		req.Header.Set(p.header, p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("posting message: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("the service returned HTTP %d", resp.StatusCode)
	}
	return &SendResult{}, nil
}

// Send posts a text message.
func (p *HTTPProvider) Send(target, text, parseMode string) (*SendResult, error) {
	return p.SendMessage(target, Message{Text: text, ParseMode: parseMode})
}

// SendPhoto posts a photo with its caption.
func (p *HTTPProvider) SendPhoto(target, photo, caption, parseMode string) (*SendResult, error) {
	return p.SendMessage(target, Message{Photo: photo, Caption: caption, ParseMode: parseMode})
}

// Edit is not supported: a message that was handed over can't be changed.
func (p *HTTPProvider) Edit(string, int, string, string) error { return ErrEditNotSupported }
