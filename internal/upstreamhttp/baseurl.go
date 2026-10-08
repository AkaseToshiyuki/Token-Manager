package upstreamhttp

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

type baseURL struct {
	scheme    string
	hostname  string
	port      string
	urlHost   string
	canonical string
}

// CanonicalizeBaseURL validates an administrator-supplied backend base URL
// and returns its unique storage representation. Network policy is evaluated
// separately by New because DNS validation requires a context and resolver.
func CanonicalizeBaseURL(raw string) (string, error) {
	parsed, err := parseBaseURL(raw)
	if err != nil {
		return "", err
	}
	return parsed.canonical, nil
}

// NormalizeServerBaseURL accepts the common OpenAI API base suffix only at
// the management input boundary. Storage and transports still use origins.
func NormalizeServerBaseURL(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", newError(CodeInvalidBaseURL)
	}
	if (strings.HasSuffix(raw, "/v1/") || strings.HasSuffix(raw, "/v1")) &&
		(parsed.RawPath != "" || (parsed.Path != "/v1/" && parsed.Path != "/v1")) {
		return "", newError(CodeInvalidBaseURL)
	}
	if strings.HasSuffix(raw, "/v1/") {
		raw = strings.TrimSuffix(raw, "/v1/")
	} else if strings.HasSuffix(raw, "/v1") {
		raw = strings.TrimSuffix(raw, "/v1")
	}
	return CanonicalizeBaseURL(raw)
}

func parseBaseURL(raw string) (baseURL, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || containsUnsafeURLByte(raw) || strings.Contains(raw, `\`) {
		return baseURL{}, newError(CodeInvalidBaseURL)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" || parsed.User != nil || parsed.Host == "" {
		return baseURL{}, newError(CodeInvalidBaseURL)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return baseURL{}, newError(CodeInvalidBaseURL)
	}
	if parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || parsed.RawFragment != "" || parsed.RawPath != "" {
		return baseURL{}, newError(CodeInvalidBaseURL)
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return baseURL{}, newError(CodeInvalidBaseURL)
	}
	if strings.Contains(parsed.Host, "%") {
		// Reject both escaped authority bytes and IPv6 zones.
		return baseURL{}, newError(CodeInvalidBaseURL)
	}
	if strings.HasSuffix(parsed.Host, ":") {
		return baseURL{}, newError(CodeInvalidBaseURL)
	}

	hostname := parsed.Hostname()
	if hostname == "" || !asciiOnly(hostname) {
		return baseURL{}, newError(CodeInvalidBaseURL)
	}
	hostname = strings.ToLower(hostname)

	bracketed := strings.HasPrefix(parsed.Host, "[")
	address, addressErr := netip.ParseAddr(hostname)
	if addressErr == nil {
		if bracketed != address.Is6() {
			return baseURL{}, newError(CodeInvalidBaseURL)
		}
		address = address.Unmap()
		hostname = address.String()
	} else {
		if bracketed {
			return baseURL{}, newError(CodeInvalidBaseURL)
		}
		if ambiguousNumericHost(hostname) {
			return baseURL{}, newError(CodeInvalidBaseURL)
		}
		var valid bool
		hostname, valid = canonicalDNSName(hostname)
		if !valid {
			return baseURL{}, newError(CodeInvalidBaseURL)
		}
	}

	port := parsed.Port()
	if port != "" {
		portNumber, parseErr := strconv.Atoi(port)
		if parseErr != nil || portNumber < 1 || portNumber > 65535 {
			return baseURL{}, newError(CodeInvalidBaseURL)
		}
		port = strconv.Itoa(portNumber)
	}
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}
	dialPort := port
	if dialPort == "" {
		dialPort = defaultPort
	}
	canonicalPort := port
	if canonicalPort == defaultPort {
		canonicalPort = ""
	}

	urlHost := hostname
	if addressErr == nil && address.Is6() {
		urlHost = "[" + hostname + "]"
	}
	if canonicalPort != "" {
		urlHost = net.JoinHostPort(hostname, canonicalPort)
	}

	return baseURL{
		scheme:    scheme,
		hostname:  hostname,
		port:      dialPort,
		urlHost:   urlHost,
		canonical: scheme + "://" + urlHost,
	}, nil
}

func containsUnsafeURLByte(value string) bool {
	for index := range len(value) {
		if value[index] <= 0x20 || value[index] == 0x7f {
			return true
		}
	}
	return false
}

func asciiOnly(value string) bool {
	for index := range len(value) {
		if value[index] > 0x7f {
			return false
		}
	}
	return true
}

func ambiguousNumericHost(hostname string) bool {
	allDecimal := true
	for index := range len(hostname) {
		if (hostname[index] < '0' || hostname[index] > '9') && hostname[index] != '.' {
			allDecimal = false
			break
		}
	}
	if allDecimal {
		return true
	}
	lower := strings.ToLower(hostname)
	if strings.HasPrefix(lower, "0x") {
		return true
	}
	for _, label := range strings.Split(lower, ".") {
		if strings.HasPrefix(label, "0x") {
			return true
		}
	}
	return false
}

func canonicalDNSName(hostname string) (string, bool) {
	if strings.HasSuffix(hostname, ".") {
		hostname = strings.TrimSuffix(hostname, ".")
	}
	if hostname == "" || len(hostname) > 253 || strings.HasSuffix(hostname, ".") {
		return "", false
	}
	for _, label := range strings.Split(hostname, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for index := range len(label) {
			character := label[index]
			if (character >= 'a' && character <= 'z') ||
				(character >= '0' && character <= '9') || character == '-' {
				continue
			}
			return "", false
		}
	}
	return hostname, true
}
