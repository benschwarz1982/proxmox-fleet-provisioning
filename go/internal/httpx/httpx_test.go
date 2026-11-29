package httpx

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestRedactDropsURL(t *testing.T) {
	inner := errors.New("connection reset")
	err := Redact(&url.Error{Op: "Put", URL: "https://acct.blob.core.windows.net/iso/x.iso?sig=secret", Err: inner})
	if strings.Contains(err.Error(), "secret") || !errors.Is(err, inner) {
		t.Fatalf("got %v", err)
	}
}
