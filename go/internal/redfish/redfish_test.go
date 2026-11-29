package redfish

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMessageID(t *testing.T) {
	if got := MessageID([]byte(`{"error":{"@Message.ExtendedInfo":[{"MessageId":"iLO.2.15.UnableToModifyDuringSystemPOST"}]}}`)); got != "iLO.2.15.UnableToModifyDuringSystemPOST" {
		t.Errorf("got %q", got)
	}
	for _, raw := range []string{``, `null`, `{"error":{}}`, `not json`} {
		if got := MessageID([]byte(raw)); got != "" {
			t.Errorf("MessageID(%q) = %q", raw, got)
		}
	}
}

func TestDo(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "admin" || p != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"@Message.ExtendedInfo":[{"MessageId":"iLO.2.15.UnableToModifyDuringSystemPOST"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"Model":"ProLiant DL160 Gen10","Boot":{"BootOrder":["Boot0001"]}}`))
	}))
	defer srv.Close()
	c := New(srv.URL, "admin", "pw")
	var sys ComputerSystem
	if err := c.Get(context.Background(), System, &sys); err != nil || sys.Model != "ProLiant DL160 Gen10" || len(sys.Boot.Order) != 1 {
		t.Fatalf("Get: %+v %v", sys, err)
	}
	err := c.Patch(context.Background(), System, map[string]any{})
	se, ok := errors.AsType[*StatusError](err)
	if !ok || se.Status != 400 || se.MessageID != "iLO.2.15.UnableToModifyDuringSystemPOST" {
		t.Fatalf("Patch: %v", err)
	}
	if err := New(srv.URL, "admin", "wrong").Get(context.Background(), System, nil); err == nil {
		t.Fatal("wrong password must fail")
	}
}

func TestNoKeepAlives(t *testing.T) {
	c := New("https://ilo.invalid", "u", "p")
	if tr, ok := c.http.Transport.(*http.Transport); !ok || !tr.DisableKeepAlives {
		t.Fatal("iLO requests must not reuse connections")
	}
}
