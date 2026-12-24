package app

import (
	"context"
	"net/http"
	"net/url"
	"os"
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
	return url.Parse(normalizeOutboundProxyURL(proxy))
}

func runningInContainer() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	return false
}

func normalizeOutboundProxyURL(proxy string) string {
	return normalizeOutboundProxyURLWith(proxy, runningInContainer())
}

func normalizeOutboundProxyURLWith(proxy string, inContainer bool) string {
	trimmed := strings.TrimSpace(proxy)
	if trimmed == "" || !inContainer {
		return trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return trimmed
	}
	if port := parsed.Port(); port != "" {
		parsed.Host = "host.docker.internal:" + port
	} else {
		parsed.Host = "host.docker.internal"
	}
	return parsed.String()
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
