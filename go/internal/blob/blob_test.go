package blob

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadErrorsHideNameAndToken(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/iso/redirect.iso" {
			http.Redirect(w, r, "https://elsewhere.invalid/", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("x-ms-error-code", "AuthenticationFailed")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(file, []byte("iso"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := NewHTTPClient(false)
	client.Transport = srv.Client().Transport
	s := Store{Endpoint: srv.URL, Container: "iso", SASToken: "sig=topsecret", HTTP: client}
	for _, tc := range []struct{ name, token string }{
		{"pve-node14-pve9.3-1-0123456789abcdef.iso", "sig=topsecret"},
		{"redirect.iso", "sig=topsecret"},
		{"pve-node14-pve9.3-1-0123456789abcdef.iso", "sig=top secret\n"},
	} {
		s.SASToken = tc.token
		err := s.Upload(context.Background(), tc.name, "the custom ISO", file)
		if err == nil {
			t.Fatalf("%s: want an error", tc.name)
		}
		if msg := err.Error(); strings.Contains(msg, "topsecret") || strings.Contains(msg, "top secret") ||
			strings.Contains(msg, "0123456789abcdef") || !strings.Contains(msg, "the custom ISO") {
			t.Errorf("error leaks details or lacks the label: %s", msg)
		}
	}
}

func TestDownloadRedirects(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-http":
			http.Redirect(w, r, "http://example.invalid/x.iso", http.StatusFound)
		case "/to-https":
			http.Redirect(w, r, "/x.iso", http.StatusFound)
		default:
			_, _ = w.Write([]byte("iso"))
		}
	}))
	defer srv.Close()
	client := NewHTTPClient(true)
	client.Transport = srv.Client().Transport
	dest := filepath.Join(t.TempDir(), "x.iso")
	const want = "e0e4548df88a35d5854d052281c5deedad16f286f82cb2c23f2f9dea494834ac" // sha256("iso")
	if sum, err := Download(context.Background(), client, srv.URL+"/to-https", dest, "test", nil); err != nil || sum != want {
		t.Fatalf("https redirect: %q %v", sum, err)
	}
	if _, err := Download(context.Background(), client, srv.URL+"/to-http", dest, "test", nil); err == nil {
		t.Fatal("redirect to http must fail")
	}
}
