package notify

import "errors"

// Sentinel errors for providers that don't support all operations.
var (
	ErrEditNotSupported  = errors.New("provider does not support editing messages")
	ErrPhotoNotSupported = errors.New("provider does not support sending photos")
)

// Provider delivers notifications to an external service (Telegram, Slack, etc.).
// Implementations must be safe for concurrent use.
type Provider interface {
	// Send delivers a text message and returns the external message ID.
	Send(target, text, parseMode string) (*SendResult, error)

	// Edit updates a previously sent message. Not all providers support this —
	// return ErrEditNotSupported if the provider cannot edit messages.
	Edit(target string, messageID int, text, parseMode string) error

	// SendPhoto delivers an image with an optional caption.
	// Not all providers support this — return ErrPhotoNotSupported.
	SendPhoto(target, photo, caption, parseMode string) (*SendResult, error)
}

// Message is a whole notification, for providers that pass it on to a service
// that decides for itself what to do with each channel and level.
type Message struct {
	Channel   string `json:"channel,omitempty"`
	Level     string `json:"level,omitempty"`
	Text      string `json:"text,omitempty"`
	ParseMode string `json:"parse_mode,omitempty"`
	Photo     string `json:"photo,omitempty"`
	Caption   string `json:"caption,omitempty"`
}

// MessageSender is implemented by providers that want the whole Message
// instead of its text alone.
type MessageSender interface {
	SendMessage(target string, m Message) (*SendResult, error)
}

// SendResult holds the response from a provider after sending a message.
type SendResult struct {
	MessageID int `json:"message_id"`
}
