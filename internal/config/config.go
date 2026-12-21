package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultListenAddr         = "127.0.0.1:8443"
	DefaultMaxUploadBytes     = 100 * 1024 * 1024 // 100 MiB
	DefaultSessionTTLHours    = 24 * 30           // 30 days
	DefaultEventRetentionDays = 7
	DefaultDeviceName         = "SignalRelay"
	DefaultPushSubject        = "https://signalrelay.app"
)

type Config struct {
	ListenAddr         string          `yaml:"listen_addr"`
	DataDir            string          `yaml:"data_dir"`
	PasswordHash       string          `yaml:"password_hash"`
	AllowedOrigins     []string        `yaml:"allowed_origins,omitempty"`
	TrustedProxies     []string        `yaml:"trusted_proxies,omitempty"`
	DevInsecureCookie  bool            `yaml:"dev_insecure_cookie,omitempty"`
	MaxUploadBytes     int64           `yaml:"max_upload_bytes,omitempty"`
	SessionTTLHours    int             `yaml:"session_ttl_hours,omitempty"`
	EventRetentionDays int             `yaml:"event_retention_days,omitempty"`
	SignalCLI          SignalCLIConfig `yaml:"signal_cli"`
	Push               PushConfig      `yaml:"push"`

	// Ephemeral plaintext password loaded from SIGNAL_RELAY_PASSWORD env var (never saved to disk).
	EnvPassword string `yaml:"-"`
}

type SignalCLIConfig struct {
	// Mode is "managed" (spawn signal-cli daemon subprocess) or "external" (connect to existing socket/TCP).
	Mode             string `yaml:"mode"`
	Binary           string `yaml:"binary,omitempty"`
	ConfigDir        string `yaml:"config_dir,omitempty"`
	SocketPath       string `yaml:"socket_path,omitempty"`
	TCPAddr          string `yaml:"tcp_addr,omitempty"`
	Account          string `yaml:"account,omitempty"`
	DeviceName       string `yaml:"device_name,omitempty"`
	SendReadReceipts bool   `yaml:"send_read_receipts,omitempty"`
}

type PushConfig struct {
	Subject string `yaml:"subject,omitempty"`
}

func DefaultDataDir() string {
	cfgDir, err := os.UserConfigDir()
	if err != nil || cfgDir == "" {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".signal-relay")
	}
	return filepath.Join(cfgDir, "signal-relay")
}

func DefaultConfigPath() string {
	if p := os.Getenv("SIGNAL_RELAY_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(DefaultDataDir(), "config.yaml")
}

func Default() *Config {
	dataDir := DefaultDataDir()
	return &Config{
		ListenAddr:         DefaultListenAddr,
		DataDir:            dataDir,
		MaxUploadBytes:     DefaultMaxUploadBytes,
		SessionTTLHours:    DefaultSessionTTLHours,
		EventRetentionDays: DefaultEventRetentionDays,
		SignalCLI: SignalCLIConfig{
			Mode:       "managed",
			Binary:     "signal-cli",
			DeviceName: DefaultDeviceName,
		},
		Push: PushConfig{
			Subject: DefaultPushSubject,
		},
	}
}

// Load reads config from YAML if present, applies defaults, and overlays env vars.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path == "" {
		path = DefaultConfigPath()
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
	} else {
		if err := yaml.Unmarshal(raw, cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}

	cfg.applyEnv()
	cfg.applyDefaults()

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyEnv() {
	if v := os.Getenv("SIGNAL_RELAY_LISTEN_ADDR"); v != "" {
		c.ListenAddr = v
	}
	if v := os.Getenv("SIGNAL_RELAY_DATA_DIR"); v != "" {
		c.DataDir = v
	}
	if v := os.Getenv("SIGNAL_RELAY_PASSWORD"); v != "" {
		c.EnvPassword = v
	}
	if v := os.Getenv("SIGNAL_RELAY_ALLOWED_ORIGINS"); v != "" {
		parts := strings.Split(v, ",")
		origins := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				origins = append(origins, p)
			}
		}
		c.AllowedOrigins = origins
	}
	if v := os.Getenv("SIGNAL_RELAY_TRUSTED_PROXIES"); v != "" {
		parts := strings.Split(v, ",")
		proxies := make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				proxies = append(proxies, p)
			}
		}
		c.TrustedProxies = proxies
	}
	if v := os.Getenv("SIGNAL_RELAY_DEV_INSECURE_COOKIE"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			c.DevInsecureCookie = b
		}
	}
	if v := os.Getenv("SIGNAL_RELAY_SIGNAL_CLI_MODE"); v != "" {
		c.SignalCLI.Mode = v
	}
	if v := os.Getenv("SIGNAL_RELAY_SIGNAL_CLI_BINARY"); v != "" {
		c.SignalCLI.Binary = v
	}
	if v := os.Getenv("SIGNAL_RELAY_SIGNAL_CLI_CONFIG_DIR"); v != "" {
		c.SignalCLI.ConfigDir = v
	}
	if v := os.Getenv("SIGNAL_RELAY_SIGNAL_CLI_SOCKET"); v != "" {
		c.SignalCLI.SocketPath = v
	}
	if v := os.Getenv("SIGNAL_RELAY_SIGNAL_CLI_TCP"); v != "" {
		c.SignalCLI.TCPAddr = v
	}
	if v := os.Getenv("SIGNAL_RELAY_SIGNAL_CLI_ACCOUNT"); v != "" {
		c.SignalCLI.Account = v
	}
	if v := os.Getenv("SIGNAL_RELAY_DEVICE_NAME"); v != "" {
		c.SignalCLI.DeviceName = v
	}
	if v := os.Getenv("SIGNAL_RELAY_PUSH_SUBJECT"); v != "" {
		c.Push.Subject = v
	}
}

func (c *Config) applyDefaults() {
	if c.ListenAddr == "" {
		c.ListenAddr = DefaultListenAddr
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir()
	}
	c.DataDir = expandHome(c.DataDir)
	if c.MaxUploadBytes <= 0 {
		c.MaxUploadBytes = DefaultMaxUploadBytes
	}
	if c.SessionTTLHours <= 0 {
		c.SessionTTLHours = DefaultSessionTTLHours
	}
	if c.EventRetentionDays <= 0 {
		c.EventRetentionDays = DefaultEventRetentionDays
	}
	if c.SignalCLI.Mode == "" {
		c.SignalCLI.Mode = "managed"
	}
	if c.SignalCLI.Binary == "" {
		c.SignalCLI.Binary = "signal-cli"
	}
	if c.SignalCLI.DeviceName == "" {
		c.SignalCLI.DeviceName = DefaultDeviceName
	}
	if c.SignalCLI.ConfigDir != "" {
		c.SignalCLI.ConfigDir = expandHome(c.SignalCLI.ConfigDir)
	}
	if c.SignalCLI.SocketPath != "" {
		c.SignalCLI.SocketPath = expandHome(c.SignalCLI.SocketPath)
	}
	// On Windows, signal-cli daemon uses TCP loopback rather than Unix domain sockets.
	if runtime.GOOS == "windows" && c.SignalCLI.TCPAddr == "" && c.SignalCLI.SocketPath == "" {
		c.SignalCLI.TCPAddr = "127.0.0.1:7583"
	}
	if c.Push.Subject == "" {
		c.Push.Subject = DefaultPushSubject
	}
}

func (c *Config) Validate() error {
	switch c.SignalCLI.Mode {
	case "managed", "external", "disabled":
	default:
		return fmt.Errorf("invalid signal_cli.mode %q: must be 'managed', 'external', or 'disabled'", c.SignalCLI.Mode)
	}
	return nil
}

func (c *Config) DBPath() string {
	return filepath.Join(c.DataDir, "signal-relay.db")
}

func (c *Config) MediaDir() string {
	return filepath.Join(c.DataDir, "media")
}

func (c *Config) StagingDir() string {
	return filepath.Join(c.DataDir, "staging")
}

func (c *Config) SocketPathResolved() string {
	if c.SignalCLI.SocketPath != "" {
		return c.SignalCLI.SocketPath
	}
	return filepath.Join(c.DataDir, "signal-cli.sock")
}

func (c *Config) Save(path string) error {
	if path == "" {
		path = DefaultConfigPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	data, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename config: %w", err)
	}
	return nil
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
