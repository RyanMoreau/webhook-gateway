package notify

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/ryanmoreau/webhook-gateway/internal/config"
)

// channel is a resolved channel: a provider instance + target (chat ID, etc.).
type channel struct {
	provider Provider
	target   string
	fallback string // channel name; empty = none
}

// Handler serves the POST /notify and POST /notify/edit endpoints.
type Handler struct {
	channels  map[string]channel
	authToken string // if non-empty, requires X-Notify-Token header
	stats     *Stats
}

// Stats tracks notification metrics.
type Stats struct {
	Sent   atomic.Int64
	Failed atomic.Int64
	Edits  atomic.Int64
}

// Snapshot returns a point-in-time copy of notification stats.
func (s *Stats) Snapshot() map[string]int64 {
	return map[string]int64{
		"notifications_sent":   s.Sent.Load(),
		"notifications_failed": s.Failed.Load(),
		"notifications_edits":  s.Edits.Load(),
	}
}

// NewHandler creates a notification handler from config. It instantiates
// providers and wires each channel to its provider. Returns nil if no
// channels are configured.
func NewHandler(cfg config.NotifyConfig) (*Handler, error) {
	if len(cfg.Channels) == 0 {
		return nil, nil
	}

	// Build provider instances.
	providers := make(map[string]Provider, len(cfg.Providers))
	disabledProviders := make(map[string]bool)
	for name, pc := range cfg.Providers {
		p, err := buildProvider(pc)
		if err != nil {
			return nil, fmt.Errorf("provider %q: %w", name, err)
		}
		if p != nil {
			providers[name] = p
		} else {
			disabledProviders[name] = true
			slog.Info("provider disabled (no credentials)", "provider", name)
		}
	}

	// Wire channels to providers.
	channels := make(map[string]channel, len(cfg.Channels))
	for name, cc := range cfg.Channels {
		if disabledProviders[cc.Provider] {
			slog.Info("channel skipped (provider disabled)", "channel", name, "provider", cc.Provider)
			continue
		}
		p, ok := providers[cc.Provider]
		if !ok {
			return nil, fmt.Errorf("channel %q: unknown provider %q (not defined in providers)", name, cc.Provider)
		}
		if cc.Target == "" {
			return nil, fmt.Errorf("channel %q: no target configured", name)
		}
		channels[name] = channel{provider: p, target: cc.Target, fallback: cc.Fallback}
	}

	for name, cc := range cfg.Channels {
		if cc.Fallback == "" {
			continue
		}
		next, defined := cfg.Channels[cc.Fallback]
		if !defined || cc.Fallback == name {
			return nil, fmt.Errorf("channel %q: unknown fallback channel %q", name, cc.Fallback)
		}
		if next.Fallback != "" {
			return nil, fmt.Errorf("channel %q: fallback channel %q can't have its own fallback", name, cc.Fallback)
		}
		if _, ready := channels[cc.Fallback]; !ready {
			slog.Warn("fallback channel is not set up", "channel", name, "fallback", cc.Fallback)
		}
	}

	if len(channels) == 0 {
		return nil, nil
	}

	return &Handler{
		channels:  channels,
		authToken: cfg.AuthToken,
		stats:     &Stats{},
	}, nil
}

// buildProvider creates a Provider from config. Returns nil if credentials
// are missing (provider is disabled).
func buildProvider(pc config.ProviderConfig) (Provider, error) {
	switch pc.Type {
	case "telegram", "":
		// Returned through a check: a nil *TelegramProvider is not a nil Provider.
		if p := NewTelegramProvider(pc.BotToken); p != nil {
			return p, nil
		}
		return nil, nil
	case "http":
		if pc.TokenEnv != "" && pc.Token == "" {
			return nil, nil
		}
		header := pc.Header
		if header == "" {
			header = "Authorization"
		}
		return NewHTTPProvider(header, pc.Token), nil
	case "smtp":
		p, err := NewSMTPProvider(pc.Host, pc.Port, pc.User, pc.Password, pc.From)
		if p == nil || err != nil {
			return nil, err
		}
		return p, nil
	default:
		return nil, fmt.Errorf("unknown provider type %q", pc.Type)
	}
}

// Stats returns the handler's stats for inclusion in /health.
func (h *Handler) Stats() *Stats {
	return h.stats
}

// sendRequest is the JSON body for POST /notify.
type sendRequest struct {
	Channel   string `json:"channel"`              // logical channel name
	Level     string `json:"level,omitempty"`      // passed on to http providers; others ignore it
	Text      string `json:"text"`                 // message text (required for send)
	ParseMode string `json:"parse_mode,omitempty"` // HTML (default) or Markdown
	Photo     string `json:"photo,omitempty"`      // photo URL or file_id
	Caption   string `json:"caption,omitempty"`    // photo caption
}

// editRequest is the JSON body for POST /notify/edit.
type editRequest struct {
	Channel   string `json:"channel"`
	MessageID int    `json:"message_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode,omitempty"`
}

// ServeHTTP handles POST /notify and POST /notify/edit.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if h.authToken != "" {
		token := r.Header.Get("X-Notify-Token")
		if subtle.ConstantTimeCompare([]byte(token), []byte(h.authToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	switch r.URL.Path {
	case "/notify":
		h.handleSend(w, r)
	case "/notify/edit":
		h.handleEdit(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (h *Handler) handleSend(w http.ResponseWriter, r *http.Request) {
	var req sendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Channel == "" {
		http.Error(w, `"channel" is required`, http.StatusBadRequest)
		return
	}
	if req.Text == "" && req.Photo == "" {
		http.Error(w, `"text" or "photo" is required`, http.StatusBadRequest)
		return
	}

	ch, ok := h.channels[req.Channel]
	if !ok {
		http.Error(w, "unknown channel: "+req.Channel, http.StatusBadRequest)
		return
	}

	logger := slog.With("channel", req.Channel)

	result, err := ch.deliver(req)
	if err != nil && ch.fallback != "" {
		if next, ready := h.channels[ch.fallback]; ready {
			logger.Warn("notification failed, using the fallback", "fallback", ch.fallback, "error", err)
			var nextErr error
			if result, nextErr = next.deliver(req); nextErr != nil {
				err = fmt.Errorf("%w; fallback %s: %w", err, ch.fallback, nextErr)
			} else {
				err = nil
			}
		}
	}

	if err != nil {
		h.stats.Failed.Add(1)
		logger.Error("notification failed", "error", err)
		http.Error(w, "delivery failed: "+err.Error(), http.StatusBadGateway)
		return
	}

	h.stats.Sent.Add(1)
	logger.Info("notification sent", "message_id", result.MessageID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"ok":         true,
		"message_id": result.MessageID,
	})
}

func (ch channel) deliver(req sendRequest) (*SendResult, error) {
	if s, ok := ch.provider.(MessageSender); ok {
		return s.SendMessage(ch.target, Message(req))
	}
	if req.Photo != "" {
		return ch.provider.SendPhoto(ch.target, req.Photo, req.Caption, req.ParseMode)
	}
	return ch.provider.Send(ch.target, req.Text, req.ParseMode)
}

func (h *Handler) handleEdit(w http.ResponseWriter, r *http.Request) {
	var req editRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	if req.Channel == "" || req.MessageID == 0 || req.Text == "" {
		http.Error(w, `"channel", "message_id", and "text" are required`, http.StatusBadRequest)
		return
	}

	ch, ok := h.channels[req.Channel]
	if !ok {
		http.Error(w, "unknown channel: "+req.Channel, http.StatusBadRequest)
		return
	}

	if err := ch.provider.Edit(ch.target, req.MessageID, req.Text, req.ParseMode); err != nil {
		h.stats.Failed.Add(1)
		slog.Error("edit failed", "channel", req.Channel, "message_id", req.MessageID, "error", err)
		http.Error(w, "edit failed: "+err.Error(), http.StatusBadGateway)
		return
	}

	h.stats.Edits.Add(1)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}
