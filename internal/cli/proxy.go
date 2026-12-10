package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode"
)

var proxyEnvironmentVariables = []string{
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"ALL_PROXY",
	"http_proxy",
	"https_proxy",
	"all_proxy",
}

// proxyCommandEnv builds an explicit child-process environment slice overlaying
// the global proxy configuration onto os.Environ() without mutating the current
// process environment. When no global proxy is configured, it returns a copy of
// baseEnv untouched.
func proxyCommandEnv() ([]string, error) {
	return buildProxyCommandEnv(os.Environ())
}

func buildProxyCommandEnv(baseEnv []string) ([]string, error) {
	globalPath, err := globalConfigPath()
	if err != nil {
		return nil, err
	}
	cfg, ok, err := readConfigIfExists(globalPath)
	if err != nil {
		return nil, err
	}
	if !ok || cfg.Proxy == "" {
		return applyProxyEnv(baseEnv, ""), nil
	}

	proxy, err := normalizeProxy(cfg.Proxy)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy configuration: %w", err)
	}
	return applyProxyEnv(baseEnv, proxy), nil
}

func applyProxyEnv(baseEnv []string, proxy string) []string {
	if proxy == "" {
		return append([]string(nil), baseEnv...)
	}
	out := make([]string, 0, len(baseEnv)+len(proxyEnvironmentVariables))
	for _, kv := range baseEnv {
		key, _, hasEq := strings.Cut(kv, "=")
		if hasEq && isProxyEnvKey(key) {
			continue
		}
		out = append(out, kv)
	}
	for _, name := range proxyEnvironmentVariables {
		out = append(out, name+"="+proxy)
	}
	return out
}

func isProxyEnvKey(key string) bool {
	switch strings.ToLower(key) {
	case "http_proxy", "https_proxy", "all_proxy":
		return true
	default:
		return false
	}
}

func normalizeProxy(value string) (string, error) {
	if value == "" {
		return "", errors.New("proxy must not be empty")
	}
	if strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || r < 0x20 || r == 0x7f
	}) {
		return "", errors.New("proxy must not contain whitespace or control characters")
	}
	if strings.Contains(value, "#") {
		return "", errors.New("proxy must not contain a fragment")
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}

	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Hostname() == "" || strings.HasSuffix(parsed.Host, ":") || parsed.Opaque != "" || parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return "", errors.New("proxy must be a valid URL with a host")
	}
	if parsed.User != nil {
		return "", errors.New("proxy URL must not include credentials; use proxy environment variables instead")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", errors.New("proxy URL scheme must be http, https, socks5, or socks5h")
	}
	if port := parsed.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("proxy port must be between 1 and 65535")
		}
	}
	return value, nil
}
