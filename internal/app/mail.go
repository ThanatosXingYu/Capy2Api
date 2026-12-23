package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const defaultMailAPIBaseURL = "https://mail.qlu.edu.kg"

type mailInboxMessage struct {
	MessageID   string `json:"message_id"`
	Sender      string `json:"sender"`
	Recipients  string `json:"recipients"`
	Subject     string `json:"subject"`
	ReceivedAt  string `json:"received_at"`
	BodyText    string `json:"body_text"`
	BodyPreview string `json:"body_preview"`
}

type mailInboxResponse struct {
	Success bool   `json:"success"`
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Data    struct {
		Mailbox  string             `json:"mailbox"`
		Total    int                `json:"total"`
		Page     int                `json:"page"`
		PageSize int                `json:"page_size"`
		List     []mailInboxMessage `json:"list"`
	} `json:"data"`
}

type MailClient struct {
	config *ConfigManager
	client *http.Client
}

func NewMailClient(config *ConfigManager) *MailClient {
	return &MailClient{config: config, client: newOutboundHTTPClient(config, 30*time.Second)}
}

func mailAPIKey(snapshot ConfigSnapshot) string {
	for _, name := range []string{"JESUSMAIL_API_KEY", "CAPY2API_MAIL_API_KEY"} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return strings.TrimSpace(snapshot.MailAPIKey)
}

func mailAPIKeyConfigured(snapshot ConfigSnapshot) bool {
	return mailAPIKey(snapshot) != ""
}

func (m *MailClient) APIKey() string {
	return mailAPIKey(m.config.Snapshot())
}

func (m *MailClient) BaseURL() string {
	base := strings.TrimSpace(m.config.Snapshot().MailAPIBaseURL)
	if base == "" {
		base = defaultMailAPIBaseURL
	}
	return strings.TrimRight(base, "/")
}

func (m *MailClient) Inbox(ctx context.Context, mailbox string) (mailInboxResponse, error) {
	mailbox = strings.TrimSpace(mailbox)
	if mailbox == "" {
		return mailInboxResponse{}, errors.New("mailbox is required")
	}
	key := m.APIKey()
	if key == "" {
		return mailInboxResponse{}, errors.New("未配置 JesusMail API Key，请先在系统设置中填写")
	}
	body, err := json.Marshal(map[string]any{
		"mailbox":   mailbox,
		"page":      1,
		"page_size": 20,
		"keyword":   "",
	})
	if err != nil {
		return mailInboxResponse{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.BaseURL()+"/api/public/api/mail/inbox", bytes.NewReader(body))
	if err != nil {
		return mailInboxResponse{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-API-Key", key)
	request.Header.Set("User-Agent", m.config.Snapshot().UserAgent)
	response, err := m.client.Do(request)
	if err != nil {
		return mailInboxResponse{}, fmt.Errorf("JesusMail inbox request failed: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return mailInboxResponse{}, err
	}
	var parsed mailInboxResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return mailInboxResponse{}, fmt.Errorf("decode JesusMail inbox response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		message := strings.TrimSpace(parsed.Msg)
		if message == "" {
			message = compactError(data)
		}
		return mailInboxResponse{}, fmt.Errorf("JesusMail inbox returned %d: %s", response.StatusCode, message)
	}
	if !parsed.Success {
		message := strings.TrimSpace(parsed.Msg)
		if message == "" {
			message = "unknown error"
		}
		return mailInboxResponse{}, fmt.Errorf("JesusMail inbox rejected the request: %s", message)
	}
	return parsed, nil
}

func parseMailTime(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func (m *MailClient) LatestMessage(ctx context.Context, mailbox string) (string, time.Time, error) {
	inbox, err := m.Inbox(ctx, mailbox)
	if err != nil {
		return "", time.Time{}, err
	}
	var latestID string
	var latestTime time.Time
	for _, message := range inbox.Data.List {
		received, ok := parseMailTime(message.ReceivedAt)
		if latestID == "" || (ok && (latestTime.IsZero() || received.After(latestTime))) {
			latestID = message.MessageID
			if ok {
				latestTime = received
			}
		}
	}
	return latestID, latestTime, nil
}

var verificationCodePattern = regexp.MustCompile(`\b(\d{6})\b`)

func verificationCodeFromMessage(message mailInboxMessage) string {
	sender := strings.ToLower(message.Sender)
	subject := strings.ToLower(message.Subject)
	body := strings.ToLower(message.BodyText)
	if !strings.Contains(sender, "capy.ai") && !strings.Contains(subject, "capy") && !strings.Contains(body, "capy") {
		return ""
	}
	for _, text := range []string{message.Subject, message.BodyText, message.BodyPreview} {
		if match := verificationCodePattern.FindStringSubmatch(text); len(match) > 1 {
			return match[1]
		}
	}
	return ""
}

func (m *MailClient) WaitForCode(ctx context.Context, mailbox, ignoreMessageID string, since time.Time, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		inbox, err := m.Inbox(ctx, mailbox)
		if err != nil {
			lastErr = err
		} else {
			for _, message := range inbox.Data.List {
				if ignoreMessageID != "" && message.MessageID == ignoreMessageID {
					continue
				}
				if received, ok := parseMailTime(message.ReceivedAt); ok && received.Before(since) {
					continue
				}
				if code := verificationCodeFromMessage(message); code != "" {
					return code, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if lastErr != nil {
		return "", fmt.Errorf("等待 Capy 邮箱验证码超时: %w", lastErr)
	}
	return "", errors.New("等待 Capy 邮箱验证码超时")
}

func newOutboundHTTPClient(config *ConfigManager, timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 40
	transport.MaxIdleConnsPerHost = 10
	transport.DialContext = (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	transport.TLSHandshakeTimeout = 30 * time.Second
	transport.ResponseHeaderTimeout = timeout
	transport.Proxy = func(request *http.Request) (*url.URL, error) {
		if proxyURL := strings.TrimSpace(config.Snapshot().ProxyURL); proxyURL != "" {
			parsed, err := url.Parse(proxyURL)
			if err != nil {
				return nil, err
			}
			return parsed, nil
		}
		return http.ProxyFromEnvironment(request)
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}
