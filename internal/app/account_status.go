package app

import (
	"errors"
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
