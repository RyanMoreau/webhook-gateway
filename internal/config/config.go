package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server     ServerConfig     `yaml:"server"`
	Routes     []RouteConfig    `yaml:"routes"`
	Notify     NotifyConfig     `yaml:"notify"`
	DeadLetter DeadLetterConfig `yaml:"dead_letter"`
	Logging    LoggingConfig    `yaml:"logging"`
}

type NotifyConfig struct {
	AuthTokenEnv string                    `yaml:"auth_token_env"` // env var for bearer token; if set, requires X-Notify-Token header
	AuthToken    string                    `yaml:"-"`              // resolved at load time
	Providers    map[string]ProviderConfig `yaml:"providers"`      // keyed by provider name
	Channels     map[string]ChannelConfig  `yaml:"channels"`
}

type ProviderConfig struct {
	Type        string `yaml:"type"`          // "telegram", "http" or "smtp"
	BotTokenEnv string `yaml:"bot_token_env"` // env var name for bot/API token
	BotToken    string `yaml:"-"`             // resolved at load time

	// http: posts each message as JSON to the channel's target URL.
	Header   string `yaml:"header"`    // header that carries the token (default Authorization)
	TokenEnv string `yaml:"token_env"` // env var name for the token
	Token    string `yaml:"-"`         // resolved at load time

	// smtp: emails each message to the channel's target address.
	HostEnv     string `yaml:"host_env"`
	PortEnv     string `yaml:"port_env"`
	UserEnv     string `yaml:"user_env"`
	PasswordEnv string `yaml:"password_env"`
	FromEnv     string `yaml:"from_env"`
	Host        string `yaml:"-"` // resolved at load time, like the four below
	Port        string `yaml:"-"`
	User        string `yaml:"-"`
	Password    string `yaml:"-"`
	From        string `yaml:"-"`
}

type ChannelConfig struct {
	Provider  string `yaml:"provider"`    // references a key in providers
	ChatIDEnv string `yaml:"chat_id_env"` // env var name (optional, mutually exclusive with target)
	TargetEnv string `yaml:"target_env"`  // env var name for target; wins over target when set
	Target    string `yaml:"target"`      // literal target value (chat ID, webhook URL, etc.)
	Fallback  string `yaml:"fallback"`    // channel to use when this one can't deliver (optional)
}

type ServerConfig struct {
	Port             int           `yaml:"port"`
	ReadTimeout      time.Duration `yaml:"read_timeout"`
	WriteTimeout     time.Duration `yaml:"write_timeout"`
	MaxBodySize      int64         `yaml:"max_body_size"`
	ConcurrencyLimit int           `yaml:"concurrency_limit"`
	AllowInsecure    bool          `yaml:"allow_insecure"`
}

type RouteConfig struct {
	Path           string            `yaml:"path"`
	Signature      SignatureConfig   `yaml:"signature"`
	Idempotency    IdempotencyConfig `yaml:"idempotency"`
	Destinations   []DestConfig      `yaml:"destinations"`
	ForwardHeaders []string          `yaml:"forward_headers"`
	Retry          RetryConfig       `yaml:"retry"`
}

type SignatureConfig struct {
	Type      string        `yaml:"type"`
	Header    string        `yaml:"header"`
	SecretEnv string        `yaml:"secret_env"`
	Prefix    string        `yaml:"prefix"`
	Encoding  string        `yaml:"encoding"`
	Tolerance time.Duration `yaml:"tolerance"`
}

type IdempotencyConfig struct {
	Enabled bool          `yaml:"enabled"`
	TTL     time.Duration `yaml:"ttl"`
	KeyPath string        `yaml:"key_path"`
}

type DestConfig struct {
	URL     string            `yaml:"url"`
	Timeout time.Duration     `yaml:"timeout"`
	Headers map[string]string `yaml:"headers"` // Static headers injected on delivery; values support ${ENV_VAR} expansion
}

type RetryConfig struct {
	MaxAttempts     int           `yaml:"max_attempts"`
	Backoff         string        `yaml:"backoff"`
	InitialInterval time.Duration `yaml:"initial_interval"`
	MaxInterval     time.Duration `yaml:"max_interval"`
}

type DeadLetterConfig struct {
	Type         string `yaml:"type"`
	Path         string `yaml:"path"`
	StoreBody    *bool  `yaml:"store_body"`
	MaxBodyBytes int64  `yaml:"max_body_bytes"`
}

type LoggingConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// Load reads a YAML config file, resolves secret_env references, and validates.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	setDefaults(&cfg)

	if err := validate(&cfg); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	if err := resolveSecrets(&cfg); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// LoadReadOnly reads a YAML config file without resolving secrets.
// Useful for tools (like the TUI) that only need route/destination metadata.
func LoadReadOnly(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	setDefaults(&cfg)

	// Relax validation: allow insecure destinations and skip secret checks.
	cfg.Server.AllowInsecure = true

	if err := validate(&cfg); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	return &cfg, nil
}

func setDefaults(cfg *Config) {
	if cfg.Server.Port == 0 {
		cfg.Server.Port = 8080
	}
	if cfg.Server.ReadTimeout == 0 {
		cfg.Server.ReadTimeout = 30 * time.Second
	}
	if cfg.Server.WriteTimeout == 0 {
		cfg.Server.WriteTimeout = 30 * time.Second
	}
	if cfg.Server.MaxBodySize == 0 {
		cfg.Server.MaxBodySize = 1 << 20 // 1MB
	}
	if cfg.DeadLetter.StoreBody == nil {
		t := true
		cfg.DeadLetter.StoreBody = &t
	}

	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		if r.Signature.Encoding == "" {
			r.Signature.Encoding = "hex"
		}
		if r.Retry.MaxAttempts == 0 {
			r.Retry.MaxAttempts = 1
		}
		if r.Retry.Backoff == "" {
			r.Retry.Backoff = "exponential"
		}
		if r.Retry.InitialInterval == 0 {
			r.Retry.InitialInterval = 1 * time.Second
		}
		if r.Retry.MaxInterval == 0 {
			r.Retry.MaxInterval = 30 * time.Second
		}
		for j := range r.Destinations {
			if r.Destinations[j].Timeout == 0 {
				r.Destinations[j].Timeout = 10 * time.Second
			}
		}
	}
}

func validate(cfg *Config) error {
	if len(cfg.Routes) == 0 {
		return fmt.Errorf("at least one route is required")
	}

	for i, r := range cfg.Routes {
		if r.Path == "" {
			return fmt.Errorf("route %d: path is required", i)
		}
		if len(r.Destinations) == 0 {
			return fmt.Errorf("route %q: at least one destination is required", r.Path)
		}
		if r.Signature.Type == "" {
			return fmt.Errorf("route %q: signature type is required", r.Path)
		}
		if r.Signature.Type != "none" {
			if r.Signature.Header == "" {
				return fmt.Errorf("route %q: signature header is required", r.Path)
			}
			if r.Signature.SecretEnv == "" {
				return fmt.Errorf("route %q: signature secret_env is required", r.Path)
			}
		}
		for j, d := range r.Destinations {
			if d.URL == "" {
				return fmt.Errorf("route %q: destination %d: url is required", r.Path, j)
			}
			if !cfg.Server.AllowInsecure {
				u, err := url.Parse(d.URL)
				if err != nil {
					return fmt.Errorf("route %q: destination %d: invalid url: %w", r.Path, j, err)
				}
				if u.Scheme != "https" {
					return fmt.Errorf("route %q: destination %d: scheme must be https (got %q)", r.Path, j, u.Scheme)
				}
				if isBlockedHost(u.Hostname()) {
					return fmt.Errorf("route %q: destination %d: private/loopback address not allowed", r.Path, j)
				}
			}
		}
	}

	if cfg.DeadLetter.Type != "" && cfg.DeadLetter.Type != "file" {
		return fmt.Errorf("dead_letter type %q is not supported (only \"file\")", cfg.DeadLetter.Type)
	}

	return nil
}

// isBlockedHost returns true if the host is localhost or a literal
// private/loopback/link-local IP address.
func isBlockedHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// resolveSecrets reads secret_env values from the environment. The resolved
// secret is stored back into SecretEnv so callers can use it directly as the
// secret value.
func resolveSecrets(cfg *Config) error {
	for i := range cfg.Routes {
		r := &cfg.Routes[i]
		if r.Signature.Type == "none" {
			continue
		}
		envKey := r.Signature.SecretEnv
		val := os.Getenv(envKey)
		if val == "" {
			return fmt.Errorf("route %q: environment variable %q is not set", r.Path, envKey)
		}
		r.Signature.SecretEnv = val // now holds the actual secret

		// Expand ${ENV_VAR} in destination headers
		for j := range r.Destinations {
			for k, v := range r.Destinations[j].Headers {
				r.Destinations[j].Headers[k] = os.Expand(v, os.Getenv)
			}
		}
	}

	// Resolve notify auth token.
	if cfg.Notify.AuthTokenEnv != "" {
		cfg.Notify.AuthToken = os.Getenv(cfg.Notify.AuthTokenEnv)
	}

	// Resolve notify provider tokens.
	for name, p := range cfg.Notify.Providers {
		if p.BotTokenEnv != "" {
			p.BotToken = os.Getenv(p.BotTokenEnv)
			// Provider tokens are optional — gateway works without notifications.
		}
		for env, field := range map[*string]*string{
			&p.TokenEnv: &p.Token, &p.HostEnv: &p.Host, &p.PortEnv: &p.Port,
			&p.UserEnv: &p.User, &p.PasswordEnv: &p.Password, &p.FromEnv: &p.From,
		} {
			if *env != "" {
				*field = os.Getenv(*env)
			}
		}
		cfg.Notify.Providers[name] = p
	}

	// Resolve notify channel targets from env vars.
	for name, ch := range cfg.Notify.Channels {
		if ch.ChatIDEnv != "" {
			val := os.Getenv(ch.ChatIDEnv)
			if val != "" {
				ch.Target = val
			}
		}
		if ch.TargetEnv != "" {
			if val := os.Getenv(ch.TargetEnv); val != "" {
				ch.Target = val
			}
		}
		cfg.Notify.Channels[name] = ch
	}

	return nil
}
