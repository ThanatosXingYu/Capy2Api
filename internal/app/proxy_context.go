package app

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

type proxyOverrideKey struct{}

func withProxyOverride(ctx context.Context, proxy string) context.Context {
	proxy = strings.TrimSpace(proxy)
	if proxy == "" {
		return ctx
	}
	return context.WithValue(ctx, proxyOverrideKey{}, proxy)
}

func proxyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if value, ok := ctx.Value(proxyOverrideKey{}).(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func proxyURLForRequest(request *http.Request, configured string) (*url.URL, error) {
	proxy := proxyFromContext(request.Context())
	if proxy == "" {
		proxy = strings.TrimSpace(configured)
	}
	if proxy == "" {
		return http.ProxyFromEnvironment(request)
	}
	return url.Parse(proxy)
}

func normalizeProxyURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if err := validateProxyURL(value); err != nil {
		return "", err
	}
	return value, nil
}
