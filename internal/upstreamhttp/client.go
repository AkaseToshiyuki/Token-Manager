package upstreamhttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	defaultDNSLookupTimeout      = 2 * time.Second
	defaultConnectTimeout        = 2 * time.Second
	defaultTLSHandshakeTimeout   = 3 * time.Second
	defaultResponseHeaderTimeout = 5 * time.Second
	defaultRequestTimeout        = 8 * time.Second
	defaultIdleConnTimeout       = 30 * time.Second
	defaultMaxResponseHeaders    = 64 << 10
	maximumProbeBodyBytes        = 2 << 20
)

// Resolver is deliberately expressed in netip addresses so callers cannot
// smuggle an IPv6 zone through a DNS result.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// DialContextFunc permits deterministic tests while production uses a
// net.Dialer. The address passed to it is always an already-approved IP
// literal plus port, never the administrator-supplied hostname.
type DialContextFunc func(ctx context.Context, network, address string) (net.Conn, error)

// Options controls a single Backend client. Zero durations select the frozen
// secure defaults. AdditionalAllowedCIDRs extend, but can never override, the
// permanent destination denylist.
type Options struct {
	AdditionalAllowedCIDRs []netip.Prefix
	Resolver               Resolver
	DialContext            DialContextFunc
	DNSLookupTimeout       time.Duration
	ConnectTimeout         time.Duration
	TLSHandshakeTimeout    time.Duration
	ResponseHeaderTimeout  time.Duration
	RequestTimeout         time.Duration
	IdleConnTimeout        time.Duration
	MaxResponseHeaderBytes int64

	// rootCAs is an in-package TLS test seam. Production callers always use
	// the system trust store; Stage 2 deliberately does not expose custom CAs.
	rootCAs *x509.CertPool
}

// Request is a bounded same-origin GET. Header is cloned before use. Host and
// hop-by-hop headers cannot be overridden by a provider adapter.
type Request struct {
	Path         string
	Header       http.Header
	MaxBodyBytes int64
}

// Response is fully bounded and detached from the network connection.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// Client owns an isolated connection pool for one canonical Backend.
type Client struct {
	base      baseURL
	policy    addressPolicy
	resolver  Resolver
	dial      DialContextFunc
	dnsWait   time.Duration
	connect   time.Duration
	http      *http.Client
	transport *http.Transport
}

// New validates and canonicalizes rawBaseURL, resolves its current addresses,
// and constructs an isolated transport. DialContext repeats DNS and policy
// validation for every new connection to resist DNS rebinding.
func New(ctx context.Context, rawBaseURL string, options Options) (*Client, error) {
	base, err := parseBaseURL(rawBaseURL)
	if err != nil {
		return nil, err
	}
	policy, err := newAddressPolicy(options.AdditionalAllowedCIDRs)
	if err != nil {
		return nil, err
	}
	if err := applyOptionDefaults(&options); err != nil {
		return nil, err
	}

	client := &Client{
		base:     base,
		policy:   policy,
		resolver: options.Resolver,
		dial:     options.DialContext,
		dnsWait:  options.DNSLookupTimeout,
		connect:  options.ConnectTimeout,
	}
	if _, err := client.resolveAllowed(ctx); err != nil {
		return nil, err
	}

	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    options.rootCAs,
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            client.dialContext,
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        tlsConfig,
		TLSHandshakeTimeout:    options.TLSHandshakeTimeout,
		ResponseHeaderTimeout:  options.ResponseHeaderTimeout,
		ExpectContinueTimeout:  time.Second,
		IdleConnTimeout:        options.IdleConnTimeout,
		MaxIdleConns:           4,
		MaxIdleConnsPerHost:    2,
		MaxResponseHeaderBytes: options.MaxResponseHeaderBytes,
	}
	client.transport = transport
	client.http = &http.Client{
		Transport: transport,
		Timeout:   options.RequestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			// Returning ErrUseLastResponse prevents the follow and leaves the
			// original bounded response available for stable classification.
			return http.ErrUseLastResponse
		},
	}
	return client, nil
}

// BaseURL returns the canonical, credential-free URL suitable for storage.
func (client *Client) BaseURL() string { return client.base.canonical }

// CloseIdleConnections must be called when a Backend is edited, disabled, or
// archived so no pooled connection survives the configuration revision.
func (client *Client) CloseIdleConnections() {
	if client != nil && client.transport != nil {
		client.transport.CloseIdleConnections()
	}
}

// Get performs one bounded same-origin GET and always closes the response
// body. It never returns an error containing the target URL or request header.
func (client *Client) Get(ctx context.Context, input Request) (Response, error) {
	if client == nil || client.http == nil || input.MaxBodyBytes <= 0 || input.MaxBodyBytes > maximumProbeBodyBytes {
		return Response{}, newError(CodeInvalidRequest)
	}
	endpoint, err := parseEndpoint(input.Path)
	if err != nil {
		return Response{}, err
	}
	header, err := safeHeaders(input.Header)
	if err != nil {
		return Response{}, err
	}

	target := url.URL{
		Scheme:   client.base.scheme,
		Host:     client.base.urlHost,
		Path:     endpoint.Path,
		RawQuery: endpoint.RawQuery,
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return Response{}, newError(CodeInvalidRequest)
	}
	request.Header = header

	response, err := client.http.Do(request)
	if err != nil {
		return Response{}, classifyRequestError(err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode <= 399 {
		return Response{}, newError(CodeRedirectForbidden)
	}
	if response.ContentLength > input.MaxBodyBytes {
		return Response{}, newError(CodeResponseTooLarge)
	}

	limited := io.LimitReader(response.Body, input.MaxBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return Response{}, classifyRequestError(err)
	}
	if int64(len(body)) > input.MaxBodyBytes {
		return Response{}, newError(CodeResponseTooLarge)
	}
	return Response{
		StatusCode: response.StatusCode,
		Header:     response.Header.Clone(),
		Body:       body,
	}, nil
}

func applyOptionDefaults(options *Options) error {
	if options.Resolver == nil {
		options.Resolver = net.DefaultResolver
	}
	durations := []struct {
		value    *time.Duration
		fallback time.Duration
	}{
		{&options.DNSLookupTimeout, defaultDNSLookupTimeout},
		{&options.ConnectTimeout, defaultConnectTimeout},
		{&options.TLSHandshakeTimeout, defaultTLSHandshakeTimeout},
		{&options.ResponseHeaderTimeout, defaultResponseHeaderTimeout},
		{&options.RequestTimeout, defaultRequestTimeout},
		{&options.IdleConnTimeout, defaultIdleConnTimeout},
	}
	for _, duration := range durations {
		if *duration.value < 0 || *duration.value > duration.fallback {
			return newError(CodeInvalidOptions)
		}
		if *duration.value == 0 {
			*duration.value = duration.fallback
		}
	}
	if options.MaxResponseHeaderBytes < 0 || options.MaxResponseHeaderBytes > defaultMaxResponseHeaders {
		return newError(CodeInvalidOptions)
	}
	if options.MaxResponseHeaderBytes == 0 {
		options.MaxResponseHeaderBytes = defaultMaxResponseHeaders
	}
	if options.DialContext == nil {
		dialer := &net.Dialer{Timeout: options.ConnectTimeout, KeepAlive: 30 * time.Second}
		options.DialContext = dialer.DialContext
	}
	return nil
}

func (client *Client) resolveAllowed(ctx context.Context) ([]netip.Addr, error) {
	if literal, err := netip.ParseAddr(client.base.hostname); err == nil {
		literal = literal.Unmap()
		if !client.policy.permits(literal) {
			return nil, newError(CodeDestinationDenied)
		}
		return []netip.Addr{literal}, nil
	}

	lookupContext, cancel := context.WithTimeout(ctx, client.dnsWait)
	defer cancel()
	addresses, err := client.resolver.LookupNetIP(lookupContext, "ip", client.base.hostname)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
			return nil, newError(CodeCanceled)
		}
		if errors.Is(lookupContext.Err(), context.DeadlineExceeded) || isTimeout(err) {
			return nil, newError(CodeTimeout)
		}
		return nil, newError(CodeResolveFailed)
	}
	if len(addresses) == 0 {
		return nil, newError(CodeResolveFailed)
	}

	approved := make([]netip.Addr, 0, len(addresses))
	seen := make(map[netip.Addr]struct{}, len(addresses))
	for _, address := range addresses {
		address = address.Unmap()
		if !client.policy.permits(address) {
			return nil, newError(CodeDestinationDenied)
		}
		if _, exists := seen[address]; exists {
			continue
		}
		seen[address] = struct{}{}
		approved = append(approved, address)
	}
	if len(approved) == 0 {
		return nil, newError(CodeResolveFailed)
	}
	return approved, nil
}

func (client *Client) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	hostname, port, err := net.SplitHostPort(address)
	if err != nil || !strings.EqualFold(hostname, client.base.hostname) || port != client.base.port {
		return nil, newError(CodeDestinationDenied)
	}
	addresses, err := client.resolveAllowed(ctx)
	if err != nil {
		return nil, err
	}

	for _, approved := range addresses {
		connectContext, cancel := context.WithTimeout(ctx, client.connect)
		connection, dialErr := client.dial(connectContext, network, net.JoinHostPort(approved.String(), port))
		cancel()
		if dialErr == nil {
			return connection, nil
		}
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(dialErr, context.Canceled) {
			return nil, newError(CodeCanceled)
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || isTimeout(dialErr) {
			return nil, newError(CodeTimeout)
		}
	}
	return nil, newError(CodeConnectFailed)
}

func parseEndpoint(raw string) (*url.URL, error) {
	if raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || containsUnsafeURLByte(raw) || strings.Contains(raw, `\`) {
		return nil, newError(CodeInvalidRequest)
	}
	parsed, err := url.ParseRequestURI(raw)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.User != nil || parsed.Fragment != "" || parsed.RawFragment != "" || parsed.RawPath != "" {
		return nil, newError(CodeInvalidRequest)
	}
	return parsed, nil
}

func safeHeaders(source http.Header) (http.Header, error) {
	result := make(http.Header, len(source))
	for name, values := range source {
		if !validHeaderName(name) {
			return nil, newError(CodeInvalidRequest)
		}
		canonical := http.CanonicalHeaderKey(name)
		switch canonical {
		case "", "Host", "Connection", "Content-Length", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection", "Transfer-Encoding", "Upgrade", "Trailer", "Keep-Alive", "Te":
			return nil, newError(CodeInvalidRequest)
		}
		for _, value := range values {
			if containsHeaderControl(value) {
				return nil, newError(CodeInvalidRequest)
			}
			result.Add(canonical, value)
		}
	}
	return result, nil
}

func validHeaderName(value string) bool {
	if value == "" {
		return false
	}
	for index := range len(value) {
		character := value[index]
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') {
			continue
		}
		switch character {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

func containsHeaderControl(value string) bool {
	for index := range len(value) {
		if value[index] == '\r' || value[index] == '\n' || value[index] == 0 {
			return true
		}
	}
	return false
}

func classifyRequestError(err error) error {
	var classified *Error
	if errors.As(err, &classified) {
		return newError(classified.Code)
	}
	if errors.Is(err, context.Canceled) {
		return newError(CodeCanceled)
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return newError(CodeTimeout)
	}
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameError x509.HostnameError
	var certificateError x509.CertificateInvalidError
	var recordHeader tls.RecordHeaderError
	var verificationError *tls.CertificateVerificationError
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostnameError) || errors.As(err, &certificateError) || errors.As(err, &recordHeader) || errors.As(err, &verificationError) {
		return newError(CodeTLSFailed)
	}
	return newError(CodeRequestFailed)
}

func isTimeout(err error) bool {
	var networkError net.Error
	return errors.As(err, &networkError) && networkError.Timeout()
}
