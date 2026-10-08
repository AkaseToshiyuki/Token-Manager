package upstreamhttp

import "testing"

func TestNormalizeServerBaseURLPreservesStrictOriginBoundary(t *testing.T) {
	for _, raw := range []string{"http://localhost:8000", "http://localhost:8000/", "http://localhost:8000/v1", "http://localhost:8000/v1/"} {
		got, err := NormalizeServerBaseURL(raw)
		if err != nil || got != "http://localhost:8000" {
			t.Fatalf("normalize %q = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"http://localhost:8000/prefix/v1", "http://localhost:8000/v1?q=1", "http://localhost:8000/v1#x", "http://localhost:8000/%76%31", "http://user:pass@localhost/v1", "http://localhost//v1", "http://localhost/v1?"} {
		if _, err := NormalizeServerBaseURL(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	if _, err := CanonicalizeBaseURL("http://localhost:8000/v1"); err == nil {
		t.Fatal("core origin validator was weakened")
	}
}
