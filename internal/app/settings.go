package app

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

type settingsResponse struct {
	ListenAddress            string    `json:"listen_address"`
	DataPath                 string    `json:"data_path"`
	CapyAPIBaseURL           string    `json:"capy_api_base_url"`
	ClerkAPIBaseURL          string    `json:"clerk_api_base_url"`
	CapyClientID             string    `json:"capy_client_id"`
	CapyClientSurface        string    `json:"capy_client_surface"`
	CapyClientFeatures       string    `json:"capy_client_features"`
	CapyTimezone             string    `json:"capy_timezone"`
	ProxyURL                 string    `json:"proxy_url"`
	CloudOnly                bool      `json:"cloud_only"`
	CapyDeviceID             string    `json:"capy_device_id"`
	MailAPIBaseURL           string    `json:"mail_api_base_url"`
	MailAPIKeyConfigured     bool      `json:"mail_api_key_configured"`
	BrowserPath              string    `json:"browser_path"`
	BrowserRemoteURL         string    `json:"browser_remote_url"`
	DevicePoolEnabled        bool      `json:"device_pool_enabled"`
	DevicePoolSize           int       `json:"device_pool_size"`
	DeviceImage              string    `json:"device_image"`
	AuditDebugEnabled        bool      `json:"audit_debug_enabled"`
	SystemPromptEnabled      bool      `json:"system_prompt_enabled"`
	SystemPrompt             string    `json:"system_prompt"`
	DefaultSystemPrompt      string    `json:"default_system_prompt"`
	RequestTimeoutSecs       int       `json:"request_timeout_seconds"`
	NoProgressTimeoutSecs    int       `json:"no_progress_timeout_seconds"`
	AuditRetentionDays       int       `json:"audit_retention_days"`
	AuditDetailRetentionDays int       `json:"audit_detail_retention_days"`
	PasswordConfigured       bool      `json:"password_configured"`
	LoadedAt                 time.Time `json:"loaded_at"`
}

type updateSettingsRequest struct {
	CapyAPIBaseURL           *string `json:"capy_api_base_url"`
	ClerkAPIBaseURL          *string `json:"clerk_api_base_url"`
	CapyClientID             *string `json:"capy_client_id"`
	CapyClientSurface        *string `json:"capy_client_surface"`
	CapyClientFeatures       *string `json:"capy_client_features"`
	CapyTimezone             *string `json:"capy_timezone"`
	ProxyURL                 *string `json:"proxy_url"`
	CloudOnly                *bool   `json:"cloud_only"`
	CapyDeviceID             *string `json:"capy_device_id"`
	MailAPIBaseURL           *string `json:"mail_api_base_url"`
	MailAPIKey               *string `json:"mail_api_key"`
	BrowserPath              *string `json:"browser_path"`
	BrowserRemoteURL         *string `json:"browser_remote_url"`
	DevicePoolEnabled        *bool   `json:"device_pool_enabled"`
	DevicePoolSize           *int    `json:"device_pool_size"`
	DeviceImage              *string `json:"device_image"`
	AdminPassword            *string `json:"admin_password"`
	AuditDebugEnabled        *bool   `json:"audit_debug_enabled"`
	SystemPromptEnabled      *bool   `json:"system_prompt_enabled"`
	SystemPrompt             *string `json:"system_prompt"`
	RequestTimeoutSecs       *int    `json:"request_timeout_seconds"`
	NoProgressTimeoutSecs    *int    `json:"no_progress_timeout_seconds"`
	AuditRetentionDays       *int    `json:"audit_retention_days"`
	AuditDetailRetentionDays *int    `json:"audit_detail_retention_days"`
}

type errorResponse struct {
	Error string `json:"error"`
}

func handleGetSettings(config *ConfigManager) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeSettingsResponse(w, http.StatusOK, config.Snapshot())
	}
}

func handleUpdateSettings(config *ConfigManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()

		var request updateSettingsRequest
		if err := decoder.Decode(&request); err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid request body"})
			return
		}
		if err := ensureJSONEOF(decoder); err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "invalid request body"})
			return
		}

		updated := config.Snapshot().Config
		if request.CapyAPIBaseURL != nil {
			updated.CapyAPIBaseURL = *request.CapyAPIBaseURL
		}
		if request.ClerkAPIBaseURL != nil {
			updated.ClerkAPIBaseURL = *request.ClerkAPIBaseURL
		}
		if request.CapyClientID != nil {
			updated.CapyClientID = *request.CapyClientID
		}
		if request.CapyClientSurface != nil {
			updated.CapyClientSurface = *request.CapyClientSurface
		}
		if request.CapyClientFeatures != nil {
			updated.CapyClientFeatures = *request.CapyClientFeatures
		}
		if request.CapyTimezone != nil {
			updated.CapyTimezone = *request.CapyTimezone
		}
		if request.ProxyURL != nil {
			updated.ProxyURL = *request.ProxyURL
		}
		if request.CloudOnly != nil {
			updated.CloudOnly = *request.CloudOnly
		}
		if request.CapyDeviceID != nil {
			updated.CapyDeviceID = *request.CapyDeviceID
		}
		if request.MailAPIBaseURL != nil {
			updated.MailAPIBaseURL = *request.MailAPIBaseURL
		}
		if request.MailAPIKey != nil && strings.TrimSpace(*request.MailAPIKey) != "" {
			updated.MailAPIKey = *request.MailAPIKey
		}
		if request.BrowserPath != nil {
			updated.BrowserPath = *request.BrowserPath
		}
		if request.BrowserRemoteURL != nil {
			updated.BrowserRemoteURL = *request.BrowserRemoteURL
		}
		if request.DevicePoolEnabled != nil {
			enabled := *request.DevicePoolEnabled
			updated.DevicePoolEnabled = &enabled
		}
		if request.DevicePoolSize != nil {
			updated.DevicePoolSize = *request.DevicePoolSize
		}
		if request.DeviceImage != nil {
			updated.DeviceImage = *request.DeviceImage
		}
		if request.AdminPassword != nil && strings.TrimSpace(*request.AdminPassword) != "" {
			updated.AdminPassword = *request.AdminPassword
		}
		if request.AuditDebugEnabled != nil {
			updated.AuditDebugEnabled = *request.AuditDebugEnabled
		}
		if request.SystemPromptEnabled != nil {
			updated.SystemPromptEnabled = *request.SystemPromptEnabled
		}
		if request.SystemPrompt != nil {
			updated.SystemPrompt = *request.SystemPrompt
		}
		if request.RequestTimeoutSecs != nil {
			updated.RequestTimeoutSecs = *request.RequestTimeoutSecs
		}
		if request.NoProgressTimeoutSecs != nil {
			updated.NoProgressTimeoutSecs = *request.NoProgressTimeoutSecs
		}
		if request.AuditRetentionDays != nil {
			updated.AuditRetentionDays = *request.AuditRetentionDays
		}
		if request.AuditDetailRetentionDays != nil {
			updated.AuditDetailRetentionDays = *request.AuditDetailRetentionDays
		}
		if err := config.Update(updated); err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
			return
		}

		writeSettingsResponse(w, http.StatusOK, config.Snapshot())
	}
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var value any
	err := decoder.Decode(&value)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errors.New("multiple JSON values")
	}
	return err
}

func writeSettingsResponse(w http.ResponseWriter, status int, snapshot ConfigSnapshot) {
	writeJSON(w, status, settingsResponse{
		ListenAddress: snapshot.ListenAddress, DataPath: snapshot.DataPath,
		CapyAPIBaseURL: snapshot.CapyAPIBaseURL, ClerkAPIBaseURL: snapshot.ClerkAPIBaseURL,
		CapyClientID: snapshot.CapyClientID, CapyClientSurface: snapshot.CapyClientSurface,
		CapyClientFeatures: snapshot.CapyClientFeatures, CapyTimezone: snapshot.CapyTimezone,
		ProxyURL: snapshot.ProxyURL, CloudOnly: snapshot.CloudOnly, CapyDeviceID: snapshot.CapyDeviceID,
		MailAPIBaseURL: snapshot.MailAPIBaseURL, MailAPIKeyConfigured: mailAPIKeyConfigured(snapshot),
		BrowserPath: snapshot.BrowserPath, BrowserRemoteURL: snapshot.BrowserRemoteURL,
		DevicePoolEnabled: devicePoolEnabled(snapshot.Config), DevicePoolSize: snapshot.DevicePoolSize, DeviceImage: snapshot.DeviceImage,
		AuditDebugEnabled:   snapshot.AuditDebugEnabled,
		SystemPromptEnabled: snapshot.SystemPromptEnabled, SystemPrompt: snapshot.SystemPrompt,
		DefaultSystemPrompt:   defaultSystemPrompt,
		RequestTimeoutSecs:    snapshot.RequestTimeoutSecs,
		NoProgressTimeoutSecs: snapshot.NoProgressTimeoutSecs,
		AuditRetentionDays:    snapshot.AuditRetentionDays, AuditDetailRetentionDays: snapshot.AuditDetailRetentionDays,
		PasswordConfigured: adminPasswordConfigured(snapshot.AdminPassword), LoadedAt: snapshot.LoadedAt,
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("encode JSON response: %v", err)
	}
}
