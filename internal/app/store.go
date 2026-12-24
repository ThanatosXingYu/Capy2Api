package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const stateVersion = 1

type UserInfo struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	Name      string `json:"name,omitempty"`
	Email     string `json:"email,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
}

type CapyCredentials struct {
	ClientCookie  string    `json:"client_cookie"`
	SessionID     string    `json:"session_id,omitempty"`
	LoginPassword string    `json:"login_password,omitempty"`
	ProxyURL      string    `json:"proxy_url,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type CapyModelLimits struct {
	Context int64 `json:"context"`
	Output  int64 `json:"output"`
}

type CapyModelPricing struct {
	Input     float64 `json:"input"`
	Output    float64 `json:"output"`
	CacheRead float64 `json:"cache_read"`
}

type CapyModel struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Provider        string            `json:"provider"`
	Auth            string            `json:"auth,omitempty"`
	Byok            bool              `json:"byok,omitempty"`
	Efforts         []string          `json:"efforts,omitempty"`
	DefaultEffort   string            `json:"default_effort,omitempty"`
	Limits          CapyModelLimits   `json:"limits"`
	Pricing         *CapyModelPricing `json:"pricing,omitempty"`
	Ads             bool              `json:"ads,omitempty"`
	OptionalAds     bool              `json:"optional_ads,omitempty"`
	Unavailable     string            `json:"unavailable,omitempty"`
	Family          string            `json:"family,omitempty"`
	KnowledgeCutoff string            `json:"knowledge_cutoff,omitempty"`
}

func (m *CapyModel) UnmarshalJSON(data []byte) error {
	var wire struct {
		ID            string   `json:"id"`
		Name          string   `json:"name"`
		Provider      string   `json:"provider"`
		Auth          string   `json:"auth"`
		Byok          bool     `json:"byok"`
		Efforts       []string `json:"efforts"`
		DefaultEffort string   `json:"defaultEffort"`
		Limits        struct {
			Context int64 `json:"context"`
			Output  int64 `json:"output"`
		} `json:"limits"`
		Pricing *struct {
			Input     float64 `json:"input"`
			Output    float64 `json:"output"`
			CacheRead float64 `json:"cacheRead"`
		} `json:"pricing"`
		Ads             *bool   `json:"ads"`
		OptionalAds     *bool   `json:"optionalAds"`
		Unavailable     *string `json:"unavailable"`
		Family          string  `json:"family"`
		KnowledgeCutoff *string `json:"knowledgeCutoff"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	m.ID = wire.ID
	m.Name = wire.Name
	m.Provider = wire.Provider
	m.Auth = wire.Auth
	m.Byok = wire.Byok
	m.Efforts = append([]string(nil), wire.Efforts...)
	m.DefaultEffort = wire.DefaultEffort
	m.Limits = CapyModelLimits{Context: wire.Limits.Context, Output: wire.Limits.Output}
	if wire.Pricing != nil {
		m.Pricing = &CapyModelPricing{Input: wire.Pricing.Input, Output: wire.Pricing.Output, CacheRead: wire.Pricing.CacheRead}
	}
	m.Ads = wire.Ads != nil && *wire.Ads
	m.OptionalAds = wire.OptionalAds != nil && *wire.OptionalAds
	if wire.Unavailable != nil {
		m.Unavailable = *wire.Unavailable
	}
	m.Family = wire.Family
	if wire.KnowledgeCutoff != nil {
		m.KnowledgeCutoff = *wire.KnowledgeCutoff
	}
	return nil
}

type CapyDevice struct {
	ID                string     `json:"id"`
	MachineID         string     `json:"machine_id,omitempty"`
	Name              string     `json:"name"`
	Hostname          string     `json:"hostname,omitempty"`
	OS                string     `json:"os,omitempty"`
	Arch              string     `json:"arch,omitempty"`
	Connected         bool       `json:"connected"`
	Access            string     `json:"access,omitempty"`
	AgentAccess       string     `json:"agent_access,omitempty"`
	ComputerUseAccess string     `json:"computer_use_access,omitempty"`
	LastConnectedAt   *time.Time `json:"last_connected_at,omitempty"`
	CreatedAt         *time.Time `json:"created_at,omitempty"`
}

type CapyPlan struct {
	PlanID           string     `json:"plan_id"`
	Name             string     `json:"name"`
	Status           string     `json:"status"`
	CanceledAt       *time.Time `json:"canceled_at,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	CurrentPeriodEnd *time.Time `json:"current_period_end,omitempty"`
}

type CapyBalance struct {
	GrantedCredits            float64           `json:"granted_credits"`
	UsedCredits               float64           `json:"used_credits"`
	RemainingCredits          float64           `json:"remaining_credits"`
	PlanRemainingCredits      *float64          `json:"plan_remaining_credits,omitempty"`
	PurchasedRemainingCredits *float64          `json:"purchased_remaining_credits,omitempty"`
	Unlimited                 bool              `json:"unlimited"`
	Sources                   []json.RawMessage `json:"sources,omitempty"`
}

type CapyIncludedBalance struct {
	Feature   string     `json:"feature"`
	Granted   float64    `json:"granted"`
	Used      float64    `json:"used"`
	Remaining float64    `json:"remaining"`
	ResetsAt  *time.Time `json:"resets_at,omitempty"`
}

type CapyBilling struct {
	Customer            bool                  `json:"customer"`
	Plans               []CapyPlan            `json:"plans"`
	Balance             *CapyBalance          `json:"balance,omitempty"`
	PaidAllowed         bool                  `json:"paid_allowed"`
	PaymentMethod       bool                  `json:"payment_method"`
	PendingInvoiceURL   *string               `json:"pending_invoice_url,omitempty"`
	DefaultMachineSize  string                `json:"default_machine_size,omitempty"`
	Included            []CapyIncludedBalance `json:"included,omitempty"`
	Period              json.RawMessage       `json:"period,omitempty"`
	MachineMemory       json.RawMessage       `json:"machine_memory,omitempty"`
	AutoReload          json.RawMessage       `json:"auto_reload,omitempty"`
	SponsoredAllowance  json.RawMessage       `json:"sponsored_allowance,omitempty"`
	SponsoredAllowances []json.RawMessage     `json:"sponsored_allowances,omitempty"`
	Comp                json.RawMessage       `json:"comp,omitempty"`
	PastDue             json.RawMessage       `json:"past_due,omitempty"`
}

type CapyUsageRoute struct {
	Route   string  `json:"route"`
	Credits float64 `json:"credits"`
}

type CapyUsage struct {
	From    *time.Time       `json:"from,omitempty"`
	To      *time.Time       `json:"to,omitempty"`
	ByRoute []CapyUsageRoute `json:"by_route,omitempty"`
}

type Account struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Note           string          `json:"note,omitempty"`
	Status         string          `json:"status"`
	Enabled        bool            `json:"enabled"`
	Credentials    CapyCredentials `json:"credentials"`
	User           UserInfo        `json:"user"`
	OrgID          string          `json:"org_id,omitempty"`
	Models         []CapyModel     `json:"models"`
	Devices        []CapyDevice    `json:"devices,omitempty"`
	Billing        *CapyBilling    `json:"billing,omitempty"`
	Usage          *CapyUsage      `json:"usage,omitempty"`
	RequestCount   int64           `json:"request_count"`
	InputTokens    int64           `json:"input_tokens"`
	OutputTokens   int64           `json:"output_tokens"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	LastSyncAt     *time.Time      `json:"last_sync_at,omitempty"`
	LastUsedAt     *time.Time      `json:"last_used_at,omitempty"`
	LastError      string          `json:"last_error,omitempty"`
	ConsecutiveErr int             `json:"consecutive_errors,omitempty"`
	ToolCapable    *bool           `json:"tool_capable,omitempty"`
	CooldownUntil  *time.Time      `json:"cooldown_until,omitempty"`
}

type AccountView struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	Note             string       `json:"note"`
	Status           string       `json:"status"`
	Enabled          bool         `json:"enabled"`
	User             UserInfo     `json:"user"`
	OrgID            string       `json:"org_id,omitempty"`
	Models           []CapyModel  `json:"models"`
	Devices          []CapyDevice `json:"devices"`
	Billing          *CapyBilling `json:"billing,omitempty"`
	Usage            *CapyUsage   `json:"usage,omitempty"`
	RequestCount     int64        `json:"request_count"`
	InputTokens      int64        `json:"input_tokens"`
	OutputTokens     int64        `json:"output_tokens"`
	CreatedAt        time.Time    `json:"created_at"`
	UpdatedAt        time.Time    `json:"updated_at"`
	LastSyncAt       *time.Time   `json:"last_sync_at,omitempty"`
	LastUsedAt       *time.Time   `json:"last_used_at,omitempty"`
	LastError        string       `json:"last_error,omitempty"`
	ToolCapable      *bool        `json:"tool_capable,omitempty"`
	CooldownUntil    *time.Time   `json:"cooldown_until,omitempty"`
	ActiveRequests   int          `json:"active_requests"`
	ConcurrencyLimit int          `json:"concurrency_limit"`
}

func (a Account) View() AccountView {
	models := make([]CapyModel, len(a.Models))
	copy(models, a.Models)
	devices := make([]CapyDevice, len(a.Devices))
	copy(devices, a.Devices)
	status := a.Status
	if strings.EqualFold(strings.TrimSpace(status), "suspended") {
		status = "banned"
	}
	return AccountView{
		ID: a.ID, Name: a.Name, Note: a.Note, Status: status, Enabled: a.Enabled, User: a.User,
		OrgID: a.OrgID, Models: models, Devices: devices, Billing: a.Billing, Usage: a.Usage,
		RequestCount: a.RequestCount, InputTokens: a.InputTokens, OutputTokens: a.OutputTokens,
		CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt, LastSyncAt: a.LastSyncAt,
		LastUsedAt: a.LastUsedAt, LastError: a.LastError,
		ToolCapable: a.ToolCapable, CooldownUntil: a.CooldownUntil,
	}
}

type APIKey struct {
	ID               string                        `json:"id"`
	Name             string                        `json:"name"`
	Prefix           string                        `json:"prefix"`
	Hash             string                        `json:"hash"`
	Secret           string                        `json:"secret,omitempty"`
	Enabled          bool                          `json:"enabled"`
	AllowedModels    []string                      `json:"allowed_models,omitempty"`
	RPMLimit         int                           `json:"rpm_limit"`
	ConcurrencyLimit int                           `json:"concurrency_limit"`
	CreatedAt        time.Time                     `json:"created_at"`
	ExpiresAt        *time.Time                    `json:"expires_at,omitempty"`
	LastUsedAt       *time.Time                    `json:"last_used_at,omitempty"`
	RequestCount     int64                         `json:"request_count"`
	InputTokens      int64                         `json:"input_tokens"`
	OutputTokens     int64                         `json:"output_tokens"`
	RouteStrategy    string                        `json:"route_strategy,omitempty"`
	RouteBindings    map[string]APIKeyRouteBinding `json:"route_bindings,omitempty"`
}

const (
	RouteStrategyFill       = "fill"
	RouteStrategyRoundRobin = "round_robin"
)

type APIKeyRouteBinding struct {
	Model     string    `json:"model"`
	AccountID string    `json:"account_id"`
	UpdatedAt time.Time `json:"updated_at"`
}

type APIKeyRouteView struct {
	Model          string    `json:"model"`
	AccountID      string    `json:"account_id"`
	AccountName    string    `json:"account_name"`
	AccountStatus  string    `json:"account_status"`
	AccountEnabled bool      `json:"account_enabled"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type APIKeyView struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Prefix           string            `json:"prefix"`
	Secret           string            `json:"secret,omitempty"`
	Enabled          bool              `json:"enabled"`
	AllowedModels    []string          `json:"allowed_models,omitempty"`
	RPMLimit         int               `json:"rpm_limit"`
	ConcurrencyLimit int               `json:"concurrency_limit"`
	CreatedAt        time.Time         `json:"created_at"`
	ExpiresAt        *time.Time        `json:"expires_at,omitempty"`
	LastUsedAt       *time.Time        `json:"last_used_at,omitempty"`
	RequestCount     int64             `json:"request_count"`
	InputTokens      int64             `json:"input_tokens"`
	OutputTokens     int64             `json:"output_tokens"`
	RouteStrategy    string            `json:"route_strategy"`
	RouteBindings    []APIKeyRouteView `json:"route_bindings,omitempty"`
}

func (key APIKey) View() APIKeyView {
	strategy := normalizeRouteStrategy(key.RouteStrategy)
	return APIKeyView{
		ID: key.ID, Name: key.Name, Prefix: key.Prefix, Enabled: key.Enabled,
		AllowedModels: append([]string(nil), key.AllowedModels...), RPMLimit: key.RPMLimit,
		ConcurrencyLimit: key.ConcurrencyLimit, CreatedAt: key.CreatedAt,
		ExpiresAt: key.ExpiresAt, LastUsedAt: key.LastUsedAt, RequestCount: key.RequestCount,
		InputTokens: key.InputTokens, OutputTokens: key.OutputTokens,
		RouteStrategy: strategy,
	}
}

func normalizeRouteStrategy(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), RouteStrategyRoundRobin) {
		return RouteStrategyRoundRobin
	}
	return RouteStrategyFill
}

func validRouteStrategy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case RouteStrategyFill, RouteStrategyRoundRobin:
		return true
	default:
		return false
	}
}

type ModelSetting struct {
	Upstream            string `json:"upstream"`
	Alias               string `json:"alias"`
	Enabled             bool   `json:"enabled"`
	ResponsesChatCompat bool   `json:"responses_chat_compat"`
}

func (s *ModelSetting) UnmarshalJSON(data []byte) error {
	var value struct {
		Upstream            string `json:"upstream"`
		Alias               string `json:"alias"`
		Enabled             bool   `json:"enabled"`
		ResponsesChatCompat *bool  `json:"responses_chat_compat"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	s.Upstream = value.Upstream
	s.Alias = value.Alias
	s.Enabled = value.Enabled
	s.ResponsesChatCompat = defaultResponsesChatCompat(value.Upstream)
	if value.ResponsesChatCompat != nil {
		s.ResponsesChatCompat = *value.ResponsesChatCompat
	}
	return nil
}

type UsageRecord struct {
	ID                          string              `json:"id"`
	Timestamp                   time.Time           `json:"timestamp"`
	Method                      string              `json:"method,omitempty"`
	Path                        string              `json:"path"`
	Model                       string              `json:"model"`
	UpstreamModel               string              `json:"upstream_model"`
	AccountID                   string              `json:"account_id,omitempty"`
	APIKeyID                    string              `json:"api_key_id,omitempty"`
	Status                      int                 `json:"status"`
	LatencyMS                   int64               `json:"latency_ms"`
	FirstTokenLatencyMS         int64               `json:"first_token_latency_ms,omitempty"`
	CompletionLatencyMS         int64               `json:"completion_latency_ms,omitempty"`
	InputTokens                 int64               `json:"input_tokens"`
	OutputTokens                int64               `json:"output_tokens"`
	TokensPerSecond             float64             `json:"tokens_per_second,omitempty"`
	CachedTokens                int64               `json:"cached_tokens,omitempty"`
	ReasoningTokens             int64               `json:"reasoning_tokens,omitempty"`
	Streaming                   bool                `json:"streaming"`
	Error                       string              `json:"error,omitempty"`
	Outcome                     string              `json:"outcome,omitempty"`
	HeadersSentAt               *time.Time          `json:"headers_sent_at,omitempty"`
	FirstSSEAt                  *time.Time          `json:"first_sse_at,omitempty"`
	LastSSEAt                   *time.Time          `json:"last_sse_at,omitempty"`
	ClientDisconnectedAt        *time.Time          `json:"client_disconnected_at,omitempty"`
	UpstreamStartedAt           *time.Time          `json:"upstream_started_at,omitempty"`
	UpstreamEndedAt             *time.Time          `json:"upstream_ended_at,omitempty"`
	UpstreamRunningAtDisconnect bool                `json:"upstream_running_at_disconnect,omitempty"`
	UpstreamCancelled           bool                `json:"upstream_cancelled,omitempty"`
	UpstreamCancelOK            bool                `json:"upstream_cancel_ok,omitempty"`
	RequestBody                 string              `json:"request_body,omitempty"`
	ResponseBody                string              `json:"response_body,omitempty"`
	RequestHeaders              map[string][]string `json:"request_headers,omitempty"`
	ResponseHeaders             map[string][]string `json:"response_headers,omitempty"`
	RetryCount                  int                 `json:"retry_count,omitempty"`
	Attempts                    []RequestAttempt    `json:"attempts,omitempty"`
}

type RequestAttempt struct {
	Attempt         int                 `json:"attempt"`
	Status          int                 `json:"status,omitempty"`
	LatencyMS       int64               `json:"latency_ms"`
	Error           string              `json:"error,omitempty"`
	ResponseBody    string              `json:"response_body,omitempty"`
	ResponseHeaders map[string][]string `json:"response_headers,omitempty"`
}

type persistedState struct {
	Version       int                     `json:"version"`
	Accounts      []Account               `json:"accounts"`
	APIKeys       []APIKey                `json:"api_keys"`
	ModelSettings map[string]ModelSetting `json:"model_settings"`
	Usage         []UsageRecord           `json:"-"`
}

type Store struct {
	path       string
	legacyPath string
	usagePath  string
	db         *sql.DB
	config     *ConfigManager
	mu         sync.RWMutex
	state      persistedState
}

func NewStore(path string, config *ConfigManager) (*Store, error) {
	return newSQLiteStore(path, config)
}

func (s *Store) encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	key, err := encryptionKey(s.config.Snapshot().EncryptionKey)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), []byte("capy2api-credentials-v1"))
	return "v1:" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Store) decrypt(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if !strings.HasPrefix(ciphertext, "v1:") {
		return "", errors.New("unsupported credential encoding")
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, "v1:"))
	if err != nil {
		return "", errors.New("invalid encrypted credential")
	}
	key, err := encryptionKey(s.config.Snapshot().EncryptionKey)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", errors.New("invalid encrypted credential")
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], []byte("capy2api-credentials-v1"))
	if err != nil {
		return "", errors.New("cannot decrypt credential; check encryption_key")
	}
	return string(plain), nil
}

func accountDefaultName(user UserInfo) string {
	email := strings.TrimSpace(user.Email)
	if at := strings.Index(email, "@"); at > 0 {
		return email[:at]
	}
	if email != "" {
		return email
	}
	if name := strings.TrimSpace(user.Name); name != "" {
		return name
	}
	return strings.TrimSpace(user.Username)
}

func isGenericAccountName(name string) bool {
	normalized := strings.ToLower(strings.TrimSpace(name))
	return normalized == "" || normalized == "capy user" || normalized == "capyuser"
}

func (s *Store) UpsertAccount(account Account, clientCookie, sessionID string) (AccountView, error) {
	encryptedCookie, err := s.encrypt(clientCookie)
	if err != nil {
		return AccountView{}, err
	}
	encryptedSession, err := s.encrypt(sessionID)
	if err != nil {
		return AccountView{}, err
	}
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	index := -1
	for i := range s.state.Accounts {
		if (account.User.ID != "" && s.state.Accounts[i].User.ID == account.User.ID) || (account.ID != "" && s.state.Accounts[i].ID == account.ID) {
			index = i
			break
		}
	}
	account.Credentials.ClientCookie = encryptedCookie
	account.Credentials.SessionID = encryptedSession
	account.UpdatedAt = now
	if index >= 0 {
		existing := s.state.Accounts[index]
		account.ID = existing.ID
		account.CreatedAt = existing.CreatedAt
		account.RequestCount = existing.RequestCount
		account.InputTokens = existing.InputTokens
		account.OutputTokens = existing.OutputTokens
		account.LastUsedAt = existing.LastUsedAt
		account.Note = existing.Note
		if isGenericAccountName(account.Name) {
			if !isGenericAccountName(existing.Name) {
				account.Name = existing.Name
			} else {
				account.Name = accountDefaultName(account.User)
			}
		}
		s.state.Accounts[index] = account
	} else {
		if account.ID == "" {
			account.ID = randomID("acc")
		}
		if isGenericAccountName(account.Name) {
			account.Name = accountDefaultName(account.User)
		}
		account.CreatedAt = now
		s.state.Accounts = append(s.state.Accounts, account)
		index = len(s.state.Accounts) - 1
	}
	if err := s.saveLocked(); err != nil {
		return AccountView{}, err
	}
	return s.state.Accounts[index].View(), nil
}

func (s *Store) ImportAccountCredentials(account Account, clientCookie, sessionID string) (AccountView, error) {
	clientCookie = strings.TrimSpace(clientCookie)
	if clientCookie == "" || strings.TrimSpace(account.User.ID) == "" {
		return AccountView{}, errors.New("account credentials require client cookie and user id")
	}
	encryptedCookie, err := s.encrypt(clientCookie)
	if err != nil {
		return AccountView{}, err
	}
	encryptedSession, err := s.encrypt(strings.TrimSpace(sessionID))
	if err != nil {
		return AccountView{}, err
	}
	now := time.Now().UTC()
	if account.Credentials.CreatedAt.IsZero() {
		account.Credentials.CreatedAt = now
	}
	if isGenericAccountName(account.Name) {
		account.Name = accountDefaultName(account.User)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for index := range s.state.Accounts {
		existing := &s.state.Accounts[index]
		if existing.User.ID != account.User.ID {
			continue
		}
		existing.Credentials.ClientCookie = encryptedCookie
		if encryptedSession != "" {
			existing.Credentials.SessionID = encryptedSession
		}
		existing.Credentials.CreatedAt = account.Credentials.CreatedAt
		existing.User = account.User
		existing.Name = strings.TrimSpace(account.Name)
		if isGenericAccountName(existing.Name) {
			existing.Name = accountDefaultName(account.User)
		}
		existing.Note = strings.TrimSpace(account.Note)
		existing.Enabled = account.Enabled
		existing.Status = "syncing"
		existing.LastError = ""
		existing.UpdatedAt = now
		if err := s.saveLocked(); err != nil {
			return AccountView{}, err
		}
		return existing.View(), nil
	}

	account.ID = randomID("acc")
	account.Status = "syncing"
	account.Credentials.ClientCookie = encryptedCookie
	account.Credentials.SessionID = encryptedSession
	account.UpdatedAt = now
	account.CreatedAt = now
	s.state.Accounts = append(s.state.Accounts, account)
	if err := s.saveLocked(); err != nil {
		return AccountView{}, err
	}
	return account.View(), nil
}

func (s *Store) Accounts() []AccountView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	views := make([]AccountView, 0, len(s.state.Accounts))
	for _, account := range s.state.Accounts {
		views = append(views, account.View())
	}
	sort.Slice(views, func(i, j int) bool { return views[i].CreatedAt.Before(views[j].CreatedAt) })
	return views
}

func (s *Store) Account(id string) (Account, string, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, account := range s.state.Accounts {
		if account.ID != id {
			continue
		}
		clientCookie, err := s.decrypt(account.Credentials.ClientCookie)
		if err != nil {
			return Account{}, "", "", err
		}
		sessionID, err := s.decrypt(account.Credentials.SessionID)
		if err != nil {
			return Account{}, "", "", err
		}
		return account, clientCookie, sessionID, nil
	}
	return Account{}, "", "", os.ErrNotExist
}

func (s *Store) SetAccountLoginPassword(accountID, password string) error {
	accountID = strings.TrimSpace(accountID)
	password = strings.TrimSpace(password)
	if accountID == "" || password == "" {
		return errors.New("account and login password are required")
	}
	encrypted, err := s.encrypt(password)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for index := range s.state.Accounts {
		if s.state.Accounts[index].ID != accountID {
			continue
		}
		s.state.Accounts[index].Credentials.LoginPassword = encrypted
		s.state.Accounts[index].UpdatedAt = time.Now().UTC()
		return s.saveLocked()
	}
	return os.ErrNotExist
}

func (s *Store) AccountLoginPassword(accountID string) (string, error) {
	s.mu.RLock()
	encrypted := ""
	found := false
	for _, account := range s.state.Accounts {
		if account.ID == strings.TrimSpace(accountID) {
			encrypted = account.Credentials.LoginPassword
			found = true
			break
		}
	}
	s.mu.RUnlock()
	if !found {
		return "", os.ErrNotExist
	}
	if strings.TrimSpace(encrypted) == "" {
		return "", errors.New("account login password is not saved")
	}
	return s.decrypt(encrypted)
}

func (s *Store) SetAccountProxy(accountID, proxy string) error {
	accountID = strings.TrimSpace(accountID)
	proxy = strings.TrimSpace(proxy)
	if accountID == "" {
		return errors.New("account id is required")
	}
	encrypted, err := s.encrypt(proxy)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for index := range s.state.Accounts {
		if s.state.Accounts[index].ID != accountID {
			continue
		}
		s.state.Accounts[index].Credentials.ProxyURL = encrypted
		s.state.Accounts[index].UpdatedAt = time.Now().UTC()
		return s.saveLocked()
	}
	return os.ErrNotExist
}

func (s *Store) AccountProxy(accountID string) (string, error) {
	s.mu.RLock()
	encrypted := ""
	found := false
	for _, account := range s.state.Accounts {
		if account.ID == strings.TrimSpace(accountID) {
			encrypted = account.Credentials.ProxyURL
			found = true
			break
		}
	}
	s.mu.RUnlock()
	if !found {
		return "", os.ErrNotExist
	}
	if strings.TrimSpace(encrypted) == "" {
		return "", nil
	}
	return s.decrypt(encrypted)
}

func (s *Store) UpdateAccount(id string, update func(*Account) error) (AccountView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Accounts {
		if s.state.Accounts[i].ID != id {
			continue
		}
		if err := update(&s.state.Accounts[i]); err != nil {
			return AccountView{}, err
		}
		s.state.Accounts[i].UpdatedAt = time.Now().UTC()
		if err := s.saveLocked(); err != nil {
			return AccountView{}, err
		}
		return s.state.Accounts[i].View(), nil
	}
	return AccountView{}, os.ErrNotExist
}

func (s *Store) UpdateAccountCredentials(id, clientCookie, sessionID string) error {
	encryptedCookie, err := s.encrypt(clientCookie)
	if err != nil {
		return err
	}
	encryptedSession, err := s.encrypt(sessionID)
	if err != nil {
		return err
	}
	_, err = s.UpdateAccount(id, func(account *Account) error {
		if encryptedCookie != "" {
			account.Credentials.ClientCookie = encryptedCookie
		}
		if encryptedSession != "" {
			account.Credentials.SessionID = encryptedSession
		}
		account.Credentials.CreatedAt = time.Now().UTC()
		return nil
	})
	return err
}

func (s *Store) DeleteAccount(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Accounts {
		if s.state.Accounts[i].ID == id {
			s.state.Accounts = append(s.state.Accounts[:i], s.state.Accounts[i+1:]...)
			return s.saveLocked()
		}
	}
	return os.ErrNotExist
}

func (s *Store) DeleteErrorAccounts() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]Account, 0, len(s.state.Accounts))
	deleted := make([]string, 0)
	for _, account := range s.state.Accounts {
		if account.Status == "error" {
			deleted = append(deleted, account.ID)
			continue
		}
		kept = append(kept, account)
	}
	if len(deleted) == 0 {
		return deleted, nil
	}
	s.state.Accounts = kept
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return deleted, nil
}

func (s *Store) DeleteBannedAccounts() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]Account, 0, len(s.state.Accounts))
	deleted := make([]string, 0)
	for _, account := range s.state.Accounts {
		if isBannedAccount(account) {
			deleted = append(deleted, account.ID)
			continue
		}
		kept = append(kept, account)
	}
	if len(deleted) == 0 {
		return deleted, nil
	}
	s.state.Accounts = kept
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return deleted, nil
}

func (s *Store) DeleteInactiveAccounts(includePaused, includeError bool) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]Account, 0, len(s.state.Accounts))
	deleted := make([]string, 0)
	for _, account := range s.state.Accounts {
		paused := !account.Enabled && (account.Status == "active" || account.Status == "paused")
		errorAccount := account.Status != "active" && account.Status != "paused"
		if (includePaused && paused) || (includeError && errorAccount) {
			deleted = append(deleted, account.ID)
			continue
		}
		kept = append(kept, account)
	}
	if len(deleted) == 0 {
		return deleted, nil
	}
	s.state.Accounts = kept
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return deleted, nil
}

func (s *Store) CreateAPIKey(name string, allowedModels []string, expiresAt *time.Time) (APIKeyView, string, error) {
	return s.CreateAPIKeyWithLimits(name, allowedModels, expiresAt, 0, 0)
}

func (s *Store) CreateAPIKeyWithLimits(name string, allowedModels []string, expiresAt *time.Time, rpmLimit, concurrencyLimit int) (APIKeyView, string, error) {
	return s.CreateAPIKeyWithRouting(name, allowedModels, expiresAt, rpmLimit, concurrencyLimit, RouteStrategyFill)
}

func (s *Store) CreateAPIKeyWithRouting(name string, allowedModels []string, expiresAt *time.Time, rpmLimit, concurrencyLimit int, routeStrategy string) (APIKeyView, string, error) {
	if rpmLimit < 0 || concurrencyLimit < 0 {
		return APIKeyView{}, "", errors.New("API key limits cannot be negative")
	}
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return APIKeyView{}, "", err
	}
	secret := "sk-capy2-" + base64.RawURLEncoding.EncodeToString(random)
	digest := sha256.Sum256([]byte(secret))
	encryptedSecret, err := s.encrypt(secret)
	if err != nil {
		return APIKeyView{}, "", err
	}
	now := time.Now().UTC()
	key := APIKey{
		ID: randomID("key"), Name: strings.TrimSpace(name), Prefix: secret[:18] + "...",
		Hash: hex.EncodeToString(digest[:]), Secret: encryptedSecret, Enabled: true, AllowedModels: uniqueStrings(allowedModels),
		RPMLimit: rpmLimit, ConcurrencyLimit: concurrencyLimit, CreatedAt: now, ExpiresAt: expiresAt,
		RouteStrategy: normalizeRouteStrategy(routeStrategy), RouteBindings: map[string]APIKeyRouteBinding{},
	}
	if key.Name == "" {
		key.Name = "API Key"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.APIKeys = append(s.state.APIKeys, key)
	if err := s.saveLocked(); err != nil {
		return APIKeyView{}, "", err
	}
	view := key.View()
	view.Secret = secret
	return view, secret, nil
}

func (s *Store) APIKeys() []APIKeyView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	views := make([]APIKeyView, 0, len(s.state.APIKeys))
	accounts := make(map[string]Account, len(s.state.Accounts))
	for _, account := range s.state.Accounts {
		accounts[account.ID] = account
	}
	for _, key := range s.state.APIKeys {
		view := key.View()
		if strings.TrimSpace(key.Secret) != "" {
			if secret, err := s.decrypt(key.Secret); err == nil {
				view.Secret = secret
			}
		}
		for _, binding := range key.RouteBindings {
			account, exists := accounts[binding.AccountID]
			route := APIKeyRouteView{
				Model: binding.Model, AccountID: binding.AccountID, UpdatedAt: binding.UpdatedAt,
			}
			if exists {
				route.AccountName = account.Name
				route.AccountStatus = account.Status
				route.AccountEnabled = account.Enabled
			}
			view.RouteBindings = append(view.RouteBindings, route)
		}
		sort.Slice(view.RouteBindings, func(i, j int) bool { return view.RouteBindings[i].Model < view.RouteBindings[j].Model })
		views = append(views, view)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].CreatedAt.After(views[j].CreatedAt) })
	return views
}

func (s *Store) AuthenticateAPIKey(secret string) (APIKey, bool) {
	digest := sha256.Sum256([]byte(secret))
	digestHex := hex.EncodeToString(digest[:])
	now := time.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, key := range s.state.APIKeys {
		if subtle.ConstantTimeCompare([]byte(key.Hash), []byte(digestHex)) != 1 {
			continue
		}
		if !key.Enabled || (key.ExpiresAt != nil && now.After(*key.ExpiresAt)) {
			return APIKey{}, false
		}
		result := key
		result.AllowedModels = append([]string(nil), key.AllowedModels...)
		if key.RouteBindings != nil {
			result.RouteBindings = make(map[string]APIKeyRouteBinding, len(key.RouteBindings))
			for model, binding := range key.RouteBindings {
				result.RouteBindings[model] = binding
			}
		}
		return result, true
	}
	return APIKey{}, false
}

func (s *Store) UpdateAPIKey(id string, name *string, enabled *bool, allowedModels *[]string, expiresAt **time.Time) (APIKeyView, error) {
	return s.UpdateAPIKeyWithLimits(id, name, enabled, allowedModels, expiresAt, nil, nil)
}

func (s *Store) UpdateAPIKeyWithLimits(id string, name *string, enabled *bool, allowedModels *[]string, expiresAt **time.Time, rpmLimit, concurrencyLimit *int) (APIKeyView, error) {
	return s.UpdateAPIKeyWithRouting(id, name, enabled, allowedModels, expiresAt, rpmLimit, concurrencyLimit, nil)
}

func (s *Store) UpdateAPIKeyWithRouting(id string, name *string, enabled *bool, allowedModels *[]string, expiresAt **time.Time, rpmLimit, concurrencyLimit *int, routeStrategy *string) (APIKeyView, error) {
	if (rpmLimit != nil && *rpmLimit < 0) || (concurrencyLimit != nil && *concurrencyLimit < 0) {
		return APIKeyView{}, errors.New("API key limits cannot be negative")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.APIKeys {
		key := &s.state.APIKeys[i]
		if key.ID != id {
			continue
		}
		if name != nil && strings.TrimSpace(*name) != "" {
			key.Name = strings.TrimSpace(*name)
		}
		if enabled != nil {
			key.Enabled = *enabled
		}
		if allowedModels != nil {
			key.AllowedModels = uniqueStrings(*allowedModels)
		}
		if rpmLimit != nil {
			key.RPMLimit = *rpmLimit
		}
		if concurrencyLimit != nil {
			key.ConcurrencyLimit = *concurrencyLimit
		}
		if routeStrategy != nil {
			key.RouteStrategy = normalizeRouteStrategy(*routeStrategy)
		}
		if expiresAt != nil {
			key.ExpiresAt = *expiresAt
		}
		if err := s.saveLocked(); err != nil {
			return APIKeyView{}, err
		}
		return key.View(), nil
	}
	return APIKeyView{}, os.ErrNotExist
}

func (s *Store) SetAPIKeyRouteBinding(keyID, model, accountID string) error {
	keyID = strings.TrimSpace(keyID)
	model = strings.TrimSpace(model)
	accountID = strings.TrimSpace(accountID)
	if keyID == "" || model == "" || accountID == "" {
		return errors.New("API key route binding requires key, model, and account")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.APIKeys {
		key := &s.state.APIKeys[i]
		if key.ID != keyID {
			continue
		}
		if key.RouteBindings == nil {
			key.RouteBindings = map[string]APIKeyRouteBinding{}
		}
		current, exists := key.RouteBindings[model]
		if exists && current.AccountID == accountID {
			return nil
		}
		key.RouteBindings[model] = APIKeyRouteBinding{Model: model, AccountID: accountID, UpdatedAt: time.Now().UTC()}
		return s.saveLocked()
	}
	return os.ErrNotExist
}

func (s *Store) APIKeyRouteAssignments(model string) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	assignments := make(map[string]string)
	for _, key := range s.state.APIKeys {
		if binding, exists := key.RouteBindings[model]; exists && binding.AccountID != "" {
			assignments[key.ID] = binding.AccountID
		}
	}
	return assignments
}

func (s *Store) DeleteAPIKey(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.APIKeys {
		if s.state.APIKeys[i].ID == id {
			s.state.APIKeys = append(s.state.APIKeys[:i], s.state.APIKeys[i+1:]...)
			return s.saveLocked()
		}
	}
	return os.ErrNotExist
}

func (s *Store) ModelSettings() map[string]ModelSetting {
	s.mu.RLock()
	defer s.mu.RUnlock()
	settings := make(map[string]ModelSetting, len(s.state.ModelSettings))
	for key, value := range s.state.ModelSettings {
		settings[key] = value
	}
	return settings
}

func (s *Store) SetModelSetting(setting ModelSetting) error {
	setting.Upstream = strings.TrimSpace(setting.Upstream)
	setting.Alias = strings.TrimSpace(setting.Alias)
	if setting.Upstream == "" {
		return errors.New("upstream model is required")
	}
	if setting.Alias == "" {
		setting.Alias = setting.Upstream
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.ModelSettings[setting.Upstream] = setting
	return s.saveLocked()
}

func (s *Store) DeleteModelSetting(upstream string) error {
	upstream = strings.TrimSpace(upstream)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.state.ModelSettings[upstream]; !exists {
		return os.ErrNotExist
	}
	delete(s.state.ModelSettings, upstream)
	return s.saveLocked()
}

func (s *Store) UsageRecords() []UsageRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]UsageRecord(nil), s.state.Usage...)
}

func (s *Store) RecordUsage(record UsageRecord) error {
	if record.ID == "" {
		record.ID = randomID("req")
	}
	if record.Timestamp.IsZero() {
		record.Timestamp = time.Now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Usage = append(s.state.Usage, record)
	compact := false
	if len(s.state.Usage) > maxUsageRecords {
		s.state.Usage = append([]UsageRecord(nil), s.state.Usage[len(s.state.Usage)-maxUsageRecords:]...)
		compact = true
	}
	for i := range s.state.Accounts {
		if s.state.Accounts[i].ID == record.AccountID {
			account := &s.state.Accounts[i]
			account.RequestCount++
			account.InputTokens += record.InputTokens
			account.OutputTokens += record.OutputTokens
			account.LastUsedAt = &record.Timestamp
			if record.Status >= 200 && record.Status < 400 && record.Outcome != "client_disconnected" {
				account.ConsecutiveErr = 0
				account.LastError = ""
			} else if record.Outcome == "" || record.Outcome == "upstream_error" || record.Outcome == "upstream_timeout" || record.Outcome == "upstream_idle_timeout" || record.Outcome == "account_unavailable" || record.Outcome == "insufficient_quota" {
				account.ConsecutiveErr++
				account.LastError = record.Error
			}
			break
		}
	}
	for i := range s.state.APIKeys {
		if s.state.APIKeys[i].ID == record.APIKeyID {
			s.state.APIKeys[i].RequestCount++
			s.state.APIKeys[i].InputTokens += record.InputTokens
			s.state.APIKeys[i].OutputTokens += record.OutputTokens
			s.state.APIKeys[i].LastUsedAt = &record.Timestamp
			break
		}
	}
	return s.saveUsageLocked(record, compact)
}

func randomID(prefix string) string {
	data := make([]byte, 9)
	if _, err := rand.Read(data); err != nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())))
		data = sum[:9]
	}
	return prefix + "_" + base64.RawURLEncoding.EncodeToString(data)
}

func uniqueStrings(values []string) []string {
	seen := map[string]struct{}{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}
