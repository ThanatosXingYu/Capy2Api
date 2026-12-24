package app

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
)

func accountSuspendedError(err error) bool {
	if err == nil {
		return false
	}
	var apiError *capyAPIError
	if errors.As(err, &apiError) {
		if suspendedText(apiError.Code) || suspendedText(apiError.Message) || suspendedText(apiError.Body) {
			return true
		}
	}
	return suspendedText(err.Error())
}

func suspendedText(value string) bool {
	lower := strings.ToLower(value)
	return strings.Contains(lower, "accountsuspended") ||
		strings.Contains(lower, "account_suspended") ||
		strings.Contains(lower, "account suspended") ||
		strings.Contains(lower, "suspended")
}

func accountStatusForError(err error) string {
	if accountSuspendedError(err) {
		return "banned"
	}
	return "error"
}

func isTransientSyncError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var apiErr *capyAPIError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusTooManyRequests || apiErr.Status >= 500
	}
	lower := strings.ToLower(err.Error())
	for _, marker := range []string{
		"connection refused", "proxyconnect", "no such host", "i/o timeout", "timeout",
		"connection reset", "broken pipe", "unexpected eof", "eof", "tls handshake",
		"server misbehaving", "network is unreachable", "temporary failure", "proxy",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func applyAccountSyncError(store *Store, accountID string, err error) AccountView {
	if err == nil {
		return AccountView{}
	}
	view, _ := store.UpdateAccount(accountID, func(account *Account) error {
		if isTransientSyncError(err) {
			if strings.EqualFold(strings.TrimSpace(account.Status), "syncing") {
				account.Status = "active"
			}
			account.LastError = err.Error()
			return nil
		}
		account.Status = accountStatusForError(err)
		account.LastError = err.Error()
		return nil
	})
	return view
}

func accountViewIsBanned(account AccountView) bool {
	if strings.EqualFold(strings.TrimSpace(account.Status), "banned") || strings.EqualFold(strings.TrimSpace(account.Status), "suspended") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(account.Status), "error") && suspendedText(account.LastError)
}

func isBannedAccount(account Account) bool {
	if strings.EqualFold(strings.TrimSpace(account.Status), "banned") || strings.EqualFold(strings.TrimSpace(account.Status), "suspended") {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(account.Status), "error") && suspendedText(account.LastError)
}
