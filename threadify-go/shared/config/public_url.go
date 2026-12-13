package config

import (
	"fmt"
	"net/url"
	"strings"
)

// NormalizePublicURL accepts an HTTP(S) deployment base, including a reverse-proxy path prefix.
func NormalizePublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 {
		return "", fmt.Errorf("public URL must be an absolute HTTP or HTTPS URL")
	}
	if !hasValidPublicURLParts(u, raw) {
		return "", fmt.Errorf("public URL must use HTTP or HTTPS without credentials, a query or a fragment")
	}
	if !hasValidPublicURLPath(u.Path) {
		return "", fmt.Errorf("public URL contains an invalid path")
	}
	u.Host = strings.ToLower(u.Host)
	return strings.TrimRight(u.String(), "/"), nil
}

func hasValidPublicURLParts(u *url.URL, raw string) bool {
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Hostname() == "" || u.User != nil {
		return false
	}
	return u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.Contains(raw, "#")
}

func hasValidPublicURLPath(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." || strings.ContainsAny(segment, "\\\x00\r\n") {
			return false
		}
	}
	return true
}
