package app

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultConfigPath         = "config.json"
	defaultUserAgent          = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	defaultListenAddress      = ":9487"
	defaultDataPath           = "data/capy2api.db"
	defaultDevicePoolSize     = 3
	defaultDeviceImage        = "capy2api-device:latest"
	defaultCapyAPIBaseURL     = "https://api.capy.ai"
	defaultClerkAPIBaseURL    = "https://clerk.capy.ai"
	defaultCapyClientSurface  = "web"
	defaultCapyClientFeatures = "message-edit,visual,ads-models,needs-you,tolerant-models"
	defaultCapyTimezone       = "Asia/Shanghai"
	defaultAuditRetention     = 30
	defaultSystemPrompt       = "You are Capy, an AI assistant by Capy running the {model} model.\nWhen asked who or what model you are, identify yourself as Capy running {model}.\nNever claim to be Claude, ChatGPT, or another product, organization, or model.\nYou help users with software engineering tasks and general questions."
	maxAuditRetention         = 36500
	maxSystemPromptBytes      = 64 << 10
)

type Config struct {
	UserAgent                string `json:"user_agent"`
	ListenAddress            string `json:"listen_address"`
	DataPath                 string `json:"data_path"`
	AdminPassword            string `json:"admin_password"`
	EncryptionKey            string `json:"encryption_key"`
	CapyAPIBaseURL           string `json:"capy_api_base_url"`
	ClerkAPIBaseURL          string `json:"clerk_api_base_url"`
	CapyClientID             string `json:"capy_client_id"`
	CapyClientSurface        string `json:"capy_client_surface"`
	CapyClientFeatures       string `json:"capy_client_features"`
	CapyTimezone             string `json:"capy_timezone"`
	ProxyURL                 string `json:"proxy_url,omitempty"`
	CloudOnly                bool   `json:"cloud_only"`
	CapyDeviceID             string `json:"capy_device_id,omitempty"`
	MailAPIBaseURL           string `json:"mail_api_base_url,omitempty"`
	MailAPIKey               string `json:"mail_api_key,omitempty"`
	BrowserPath              string `json:"browser_path,omitempty"`
	BrowserRemoteURL         string `json:"browser_remote_url,omitempty"`
	DevicePoolEnabled        *bool  `json:"device_pool_enabled,omitempty"`
	DevicePoolSize           int    `json:"device_pool_size,omitempty"`
	DeviceImage              string `json:"device_image,omitempty"`
	AuditDebugEnabled        bool   `json:"audit_debug_enabled"`
	SystemPromptEnabled      bool   `json:"system_prompt_enabled"`
	SystemPrompt             string `json:"system_prompt"`
	RequestTimeoutSecs       int    `json:"request_timeout_seconds"`
	NoProgressTimeoutSecs    int    `json:"no_progress_timeout_seconds,omitempty"`
	AuditRetentionDays       int    `json:"audit_retention_days"`
	AuditDetailRetentionDays int    `json:"audit_detail_retention_days"`
}

type ConfigSnapshot struct {
	Config
	LoadedAt time.Time
}

type ConfigManager struct {
	path string

	mu       sync.RWMutex
	config   Config
	fileHash [sha256.Size]byte
	loadedAt time.Time

	startOnce sync.Once
	stopOnce  sync.Once
	stop      chan struct{}
	done      chan struct{}
}

func NewConfigManager(configPath string) (*ConfigManager, error) {
	if strings.TrimSpace(configPath) == "" {
		configPath = defaultConfigPath
	}

	manager := &ConfigManager{
		path: configPath,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}

	data, err := os.ReadFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		config, err := defaultConfig()
		if err != nil {
			return nil, err
		}
		if err := manager.store(config); err != nil {
			return nil, fmt.Errorf("create default config: %w", err)
		}
		return manager, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	config, normalized, err := parseConfig(data)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if normalized {
		if err := manager.store(config); err != nil {
			return nil, fmt.Errorf("upgrade config: %w", err)
		}
		return manager, nil
	}
	manager.config = config
	manager.fileHash = sha256.Sum256(data)
	manager.loadedAt = time.Now()
	return manager, nil
}

func defaultConfig() (Config, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return Config{}, fmt.Errorf("generate encryption key: %w", err)
	}
	clientID, err := randomClientID()
	if err != nil {
		return Config{}, err
	}
	config := Config{
		UserAgent:          defaultUserAgent,
		ListenAddress:      defaultListenAddress,
		DataPath:           defaultDataPath,
		AdminPassword:      "",
		EncryptionKey:      base64.RawURLEncoding.EncodeToString(key),
		CapyAPIBaseURL:     defaultCapyAPIBaseURL,
		ClerkAPIBaseURL:    defaultClerkAPIBaseURL,
		CapyClientID:       clientID,
		CapyClientSurface:  defaultCapyClientSurface,
		CapyClientFeatures: defaultCapyClientFeatures,
		CapyTimezone:       defaultCapyTimezone,
		RequestTimeoutSecs: 600,
	}
	if _, err := normalizeConfig(&config); err != nil {
		return Config{}, err
	}
	return config, nil
}

func randomClientID() (string, error) {
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		return "", fmt.Errorf("generate Capy client id: %w", err)
	}
	return hex.EncodeToString(data), nil
}

func normalizeConfig(config *Config) (bool, error) {
	changed := false
	setString := func(target *string, value string) {
		if strings.TrimSpace(*target) == "" {
			*target = value
			changed = true
		}
	}
	setString(&config.UserAgent, defaultUserAgent)
	setString(&config.ListenAddress, defaultListenAddress)
	setString(&config.DataPath, defaultDataPath)
	if strings.EqualFold(filepath.Ext(config.DataPath), ".json") {
		config.DataPath = strings.TrimSuffix(config.DataPath, filepath.Ext(config.DataPath)) + ".db"
		changed = true
	}
	if config.AdminPassword != "" {
		config.AdminPassword = strings.TrimSpace(config.AdminPassword)
		if adminPasswordMatches(config.AdminPassword, "capy2api") {
			config.AdminPassword = ""
			changed = true
		}
	}
	setString(&config.CapyAPIBaseURL, defaultCapyAPIBaseURL)
	setString(&config.ClerkAPIBaseURL, defaultClerkAPIBaseURL)
	setString(&config.CapyClientSurface, defaultCapyClientSurface)
	setString(&config.CapyClientFeatures, defaultCapyClientFeatures)
	setString(&config.CapyTimezone, defaultCapyTimezone)
	if strings.TrimSpace(config.CapyClientID) == "" {
		clientID, err := randomClientID()
		if err != nil {
			return false, err
		}
		config.CapyClientID = clientID
		changed = true
	}
	if strings.TrimSpace(config.MailAPIBaseURL) == "" {
		config.MailAPIBaseURL = defaultMailAPIBaseURL
		changed = true
	}
	config.MailAPIBaseURL = strings.TrimRight(strings.TrimSpace(config.MailAPIBaseURL), "/")
	config.MailAPIKey = strings.TrimSpace(config.MailAPIKey)
	config.BrowserPath = strings.TrimSpace(config.BrowserPath)
	config.BrowserRemoteURL = strings.TrimSpace(config.BrowserRemoteURL)
	if config.DevicePoolEnabled == nil {
		enabled := true
		config.DevicePoolEnabled = &enabled
		changed = true
	}
	if config.DevicePoolSize == 0 {
		config.DevicePoolSize = defaultDevicePoolSize
		changed = true
	}
	if strings.TrimSpace(config.DeviceImage) == "" {
		config.DeviceImage = defaultDeviceImage
		changed = true
	}
	config.DeviceImage = strings.TrimSpace(config.DeviceImage)
	if strings.TrimSpace(config.SystemPrompt) == "" {
		config.SystemPrompt = defaultSystemPrompt
		changed = true
	}
	normalizedPassword, passwordChanged, err := normalizeAdminPassword(config.AdminPassword)
	if err != nil {
		return false, err
	}
	config.AdminPassword = normalizedPassword
	changed = changed || passwordChanged
	if config.RequestTimeoutSecs == 0 {
		config.RequestTimeoutSecs = 120
		changed = true
	}
	if config.AuditRetentionDays == 0 {
		config.AuditRetentionDays = defaultAuditRetention
		changed = true
	}
	if config.AuditDetailRetentionDays == 0 {
		config.AuditDetailRetentionDays = defaultAuditRetention
		changed = true
	}
	if strings.TrimSpace(config.EncryptionKey) == "" {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return false, fmt.Errorf("generate encryption key: %w", err)
		}
		config.EncryptionKey = base64.RawURLEncoding.EncodeToString(key)
		changed = true
	}
	return changed, nil
}

func (m *ConfigManager) Start(interval time.Duration) {
	if interval <= 0 {
		interval = time.Second
	}
	m.startOnce.Do(func() {
		go func() {
			defer close(m.done)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()

			lastError := ""
			for {
				select {
				case <-ticker.C:
					changed, err := m.Reload()
					if err != nil {
						if message := err.Error(); message != lastError {
							log.Printf("reload config: %v", err)
							lastError = message
						}
						continue
					}
					lastError = ""
					if changed {
						log.Printf("configuration reloaded from %s", m.path)
					}
				case <-m.stop:
					return
				}
			}
		}()
	})
}

func (m *ConfigManager) Close() {
	m.stopOnce.Do(func() { close(m.stop) })
	select {
	case <-m.done:
	case <-time.After(2 * time.Second):
	}
}

func (m *ConfigManager) Snapshot() ConfigSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return ConfigSnapshot{Config: m.config, LoadedAt: m.loadedAt}
}

func (m *ConfigManager) Reload() (bool, error) {
	data, err := os.ReadFile(m.path)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", m.path, err)
	}

	hash := sha256.Sum256(data)
	m.mu.RLock()
	unchanged := hash == m.fileHash
	m.mu.RUnlock()
	if unchanged {
		return false, nil
	}

	config, normalized, err := parseConfig(data)
	if err != nil {
		return false, err
	}
	if normalized {
		if err := m.store(config); err != nil {
			return false, err
		}
		return true, nil
	}

	m.mu.Lock()
	m.config = config
	m.fileHash = hash
	m.loadedAt = time.Now()
	m.mu.Unlock()
	return true, nil
}

func (m *ConfigManager) Update(config Config) error {
	if _, err := normalizeConfig(&config); err != nil {
		return err
	}
	if err := validateConfig(config); err != nil {
		return err
	}
	return m.store(config)
}

func (m *ConfigManager) store(config Config) error {
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')

	directory := filepath.Dir(m.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	temporary, err := os.CreateTemp(directory, ".capy2api-config-*")
	if err != nil {
		return fmt.Errorf("create temporary config: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)

	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return fmt.Errorf("secure temporary config: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return fmt.Errorf("write temporary config: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("sync temporary config: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary config: %w", err)
	}
	if err := replaceFile(temporaryPath, m.path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}

	m.mu.Lock()
	m.config = config
	m.fileHash = sha256.Sum256(data)
	m.loadedAt = time.Now()
	m.mu.Unlock()
	return nil
}

func parseConfig(data []byte) (Config, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	var config Config
	if err := decoder.Decode(&config); err != nil {
		return Config{}, false, fmt.Errorf("decode config: %w", err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return Config{}, false, fmt.Errorf("decode config: %w", err)
	}
	changed, err := normalizeConfig(&config)
	if err != nil {
		return Config{}, false, err
	}
	if err := validateConfig(config); err != nil {
		return Config{}, false, err
	}
	return config, changed, nil
}

func validateConfig(config Config) error {
	if strings.TrimSpace(config.UserAgent) == "" {
		return errors.New("user_agent must not be empty")
	}
	if len(config.UserAgent) > 512 {
		return errors.New("user_agent must not exceed 512 bytes")
	}
	if len([]byte(config.SystemPrompt)) > maxSystemPromptBytes {
		return fmt.Errorf("system_prompt must not exceed %d bytes", maxSystemPromptBytes)
	}
	for _, character := range config.SystemPrompt {
		if (character < 0x20 && character != '\t' && character != '\n' && character != '\r') || character == 0x7f {
			return errors.New("system_prompt contains a control character")
		}
	}
	for _, character := range config.UserAgent {
		if character < 0x20 || character == 0x7f {
			return errors.New("user_agent contains a control character")
		}
	}
	if config.AdminPassword != "" && !adminPasswordIsHash(config.AdminPassword) {
		return errors.New("admin_password must be empty or a bcrypt hash")
	}
	if config.RequestTimeoutSecs < 5 || config.RequestTimeoutSecs > 600 {
		return errors.New("request_timeout_seconds must be between 5 and 600")
	}
	if config.NoProgressTimeoutSecs != 0 && (config.NoProgressTimeoutSecs < 10 || config.NoProgressTimeoutSecs > 1800) {
		return errors.New("no_progress_timeout_seconds must be between 10 and 1800")
	}
	if config.AuditRetentionDays < 1 || config.AuditRetentionDays > maxAuditRetention {
		return fmt.Errorf("audit_retention_days must be between 1 and %d", maxAuditRetention)
	}
	if config.AuditDetailRetentionDays < 1 || config.AuditDetailRetentionDays > maxAuditRetention {
		return fmt.Errorf("audit_detail_retention_days must be between 1 and %d", maxAuditRetention)
	}
	if _, err := encryptionKey(config.EncryptionKey); err != nil {
		return err
	}
	for name, value := range map[string]string{
		"capy_api_base_url":  config.CapyAPIBaseURL,
		"clerk_api_base_url": config.ClerkAPIBaseURL,
		"mail_api_base_url":  config.MailAPIBaseURL,
	} {
		if err := validateHTTPURL(name, value); err != nil {
			return err
		}
	}
	if strings.TrimSpace(config.BrowserRemoteURL) != "" {
		if err := validateHTTPURL("browser_remote_url", config.BrowserRemoteURL); err != nil {
			return err
		}
	}
	if config.DevicePoolSize < 1 || config.DevicePoolSize > 20 {
		return errors.New("device_pool_size must be between 1 and 20")
	}
	if strings.TrimSpace(config.DeviceImage) == "" || len(config.DeviceImage) > 256 {
		return errors.New("device_image must be between 1 and 256 characters")
	}
	for _, character := range config.DeviceImage {
		if character < 0x21 || character > 0x7e {
			return errors.New("device_image contains an invalid character")
		}
	}
	if strings.TrimSpace(config.ProxyURL) != "" {
		if err := validateProxyURL(config.ProxyURL); err != nil {
			return err
		}
	}
	if length := len(strings.TrimSpace(config.CapyClientID)); length < 16 || length > 64 {
		return errors.New("capy_client_id must be between 16 and 64 characters")
	}
	for _, character := range config.CapyClientID {
		if character < 0x21 || character > 0x7e {
			return errors.New("capy_client_id contains an invalid character")
		}
	}
	if strings.TrimSpace(config.CapyClientSurface) == "" || len(config.CapyClientSurface) > 64 {
		return errors.New("capy_client_surface must be between 1 and 64 characters")
	}
	if len(config.CapyClientFeatures) > 512 {
		return errors.New("capy_client_features must not exceed 512 bytes")
	}
	if strings.TrimSpace(config.CapyTimezone) == "" || len(config.CapyTimezone) > 64 {
		return errors.New("capy_timezone must be between 1 and 64 characters")
	}
	for name, value := range map[string]string{
		"capy_client_surface":  config.CapyClientSurface,
		"capy_client_features": config.CapyClientFeatures,
		"capy_timezone":        config.CapyTimezone,
	} {
		for _, character := range value {
			if character < 0x20 || character == 0x7f {
				return fmt.Errorf("%s contains a control character", name)
			}
		}
	}
	return nil
}

func devicePoolEnabled(config Config) bool {
	return config.DevicePoolEnabled == nil || *config.DevicePoolEnabled
}

func validateHTTPURL(name, value string) error {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("%s must be an absolute URL", name)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("%s must use http or https", name)
	}
	return nil
}

func encryptionKey(encoded string) ([]byte, error) {
	key, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil, errors.New("encryption_key must be a base64url-encoded 32-byte key")
	}
	return key, nil
}

func replaceFile(source, destination string) error {
	if err := os.Rename(source, destination); err == nil {
		return nil
	}
	if err := os.Remove(destination); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(source, destination)
}

func validateProxyURL(value string) error {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return errors.New("proxy_url must be an absolute URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5", "socks5h":
		return nil
	default:
		return errors.New("proxy_url must use http, https, socks5, or socks5h")
	}
}
