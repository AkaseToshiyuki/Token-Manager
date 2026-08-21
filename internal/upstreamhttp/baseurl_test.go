package upstreamhttp

import (
	"strings"
	"testing"
)

func TestCanonicalizeBaseURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "lowercase scheme and host", raw: "HTTP://LOCALHOST:8000/", want: "http://localhost:8000"},
		{name: "remove DNS root label and HTTPS port", raw: "https://MODEL.INTERNAL.:443", want: "https://model.internal"},
		{name: "remove HTTP port", raw: "http://backend.internal:00080", want: "http://backend.internal"},
		{name: "retain non-default port", raw: "https://backend.internal:8443/", want: "https://backend.internal:8443"},
		{name: "IPv4", raw: "http://127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{name: "IPv6", raw: "http://[::1]:8080/", want: "http://[::1]:8080"},
		{name: "mapped IPv4", raw: "http://[::ffff:127.0.0.1]/", want: "http://127.0.0.1"},
		{name: "punycode", raw: "https://XN--BCHER-KVA.EXAMPLE/", want: "https://xn--bcher-kva.example"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := CanonicalizeBaseURL(test.raw)
			if err != nil {
				t.Fatalf("CanonicalizeBaseURL() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("CanonicalizeBaseURL() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCanonicalizeBaseURLRejectsUnsafeInput(t *testing.T) {
	t.Parallel()

	longLabel := strings.Repeat("a", 64)
	longName := strings.Repeat("a.", 126) + "aa"
	tests := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "leading whitespace", raw: " http://localhost"},
		{name: "trailing whitespace", raw: "http://localhost "},
		{name: "control", raw: "http://local\x00host"},
		{name: "backslash", raw: `http://localhost\models`},
		{name: "missing scheme", raw: "localhost:8000"},
		{name: "scheme relative", raw: "//localhost:8000"},
		{name: "unsupported scheme", raw: "file:///etc/passwd"},
		{name: "opaque URL", raw: "http:localhost"},
		{name: "userinfo", raw: "http://admin:secret@localhost"},
		{name: "path", raw: "http://localhost/v1"},
		{name: "query", raw: "http://localhost?target=other"},
		{name: "empty query", raw: "http://localhost?"},
		{name: "fragment", raw: "http://localhost#fragment"},
		{name: "encoded authority", raw: "http://local%68ost"},
		{name: "encoded path", raw: "http://localhost/%2e"},
		{name: "IPv6 zone", raw: "http://[fe80::1%25eth0]"},
		{name: "unbracketed IPv6", raw: "http://::1"},
		{name: "bracketed IPv4", raw: "http://[127.0.0.1]"},
		{name: "IPvFuture", raw: "http://[v1.model]"},
		{name: "unicode DNS", raw: "http://bücher.example"},
		{name: "underscore", raw: "http://model_backend"},
		{name: "empty DNS label", raw: "http://model..internal"},
		{name: "two root dots", raw: "http://model.internal.."},
		{name: "leading hyphen", raw: "http://-model.internal"},
		{name: "trailing hyphen", raw: "http://model-.internal"},
		{name: "long label", raw: "http://" + longLabel + ".internal"},
		{name: "long hostname", raw: "http://" + longName},
		{name: "decimal integer IPv4", raw: "http://2130706433"},
		{name: "short IPv4", raw: "http://127.1"},
		{name: "octal IPv4", raw: "http://0177.0.0.1"},
		{name: "hex IPv4", raw: "http://0x7f000001"},
		{name: "hex IPv4 label", raw: "http://0x7f.0.0.1"},
		{name: "port zero", raw: "http://localhost:0"},
		{name: "port overflow", raw: "http://localhost:65536"},
		{name: "port text", raw: "http://localhost:http"},
		{name: "empty port", raw: "http://localhost:"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := CanonicalizeBaseURL(test.raw)
			if got != "" {
				t.Errorf("CanonicalizeBaseURL() result = %q, want empty", got)
			}
			requireErrorCode(t, err, CodeInvalidBaseURL)
		})
	}
}

func TestCanonicalizeBaseURLErrorDoesNotDiscloseInput(t *testing.T) {
	t.Parallel()

	const secret = "do-not-log-this-secret"
	_, err := CanonicalizeBaseURL("http://admin:" + secret + "@localhost")
	requireErrorCode(t, err, CodeInvalidBaseURL)
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error disclosed input: %v", err)
	}
}
