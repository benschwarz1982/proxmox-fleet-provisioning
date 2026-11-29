package release

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

var (
	shaA = strings.Repeat("a", 64)
	shaB = strings.Repeat("b", 64)
	shaC = strings.Repeat("c", 64)
)

func TestLatest(t *testing.T) {
	sums := []byte(strings.Join([]string{
		shaA + "  proxmox-ve_9.2-1.iso",
		strings.ToUpper(shaB) + " *proxmox-ve_9.10-1.iso", // numeric, upper case, binary marker
		shaC + "  proxmox-ve_9.3-2.iso",
		shaA + "  proxmox-ve_9.11-1-arm64.iso",
		shaA + "  proxmox-ve_10.0-1.iso",
		"garbage",
		"xyz  proxmox-ve_9.12-1.iso",
	}, "\n"))
	if got, ok := Latest(sums, 9); !ok || got != (ISO{"proxmox-ve_9.10-1.iso", shaB}) {
		t.Fatalf("got %+v %v", got, ok)
	}
	if _, ok := Latest(sums, 8); ok {
		t.Fatal("no 8.x listed")
	}
	if (ISO{Name: "proxmox-ve_9.3-1.iso"}).Version() != "9.3-1" {
		t.Fatal("Version")
	}
}

type keys struct {
	release, other *openpgp.Entity
	keyring        string // file with the release key only
}

func newKeys(t *testing.T) keys {
	t.Helper()
	var k keys
	var err error
	if k.release, err = openpgp.NewEntity("release", "", "release@example.invalid", nil); err != nil {
		t.Fatal(err)
	}
	if k.other, err = openpgp.NewEntity("other", "", "other@example.invalid", nil); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := k.release.Serialize(&buf); err != nil {
		t.Fatal(err)
	}
	k.keyring = filepath.Join(t.TempDir(), "release.gpg")
	if err := os.WriteFile(k.keyring, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

func rawSig(t *testing.T, data []byte, signer *openpgp.Entity) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := openpgp.DetachSign(&b, signer, bytes.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func armored(t *testing.T, packets []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := armor.Encode(&out, openpgp.SignatureType, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(packets)
	_ = w.Close()
	return out.Bytes()
}

// sign returns an armored detached signature with one packet per signer.
func sign(t *testing.T, data []byte, signers ...*openpgp.Entity) []byte {
	t.Helper()
	var packets []byte
	for _, s := range signers {
		packets = append(packets, rawSig(t, data, s)...)
	}
	return armored(t, packets)
}

func TestVerify(t *testing.T) {
	k := newKeys(t)
	ring, err := ReadKeyring(k.keyring)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(shaA + "  proxmox-ve_9.4-1.iso\n")
	if err := Verify(ring, data, sign(t, data, k.release)); err != nil {
		t.Errorf("valid signature: %v", err)
	}
	if err := Verify(ring, data, sign(t, data, k.other, k.release)); err != nil {
		t.Errorf("unknown co-signer must be tolerated: %v", err)
	}
	if err := Verify(ring, append(data, 'x'), sign(t, data, k.release)); err == nil {
		t.Error("tampered data must fail")
	}
	if err := Verify(ring, data, sign(t, data, k.other)); err == nil {
		t.Error("unknown signer only must fail")
	}
	// A second, bad signature by the trusted key must fail, in any order.
	good, bad := rawSig(t, data, k.release), rawSig(t, []byte("other data"), k.release)
	for _, order := range [][][]byte{{good, bad}, {bad, good}} {
		if err := Verify(ring, data, armored(t, bytes.Join(order, nil))); err == nil {
			t.Error("a bad trusted signature next to a good one must fail")
		}
	}
}

func TestResolve(t *testing.T) {
	k := newKeys(t)
	newer := []byte(shaB + "  proxmox-ve_9.9-1.iso\n" + shaC + "  proxmox-ve_9.8-1.iso\n")
	older := []byte(shaB + "  proxmox-ve_9.0-1.iso\n")
	for _, tc := range []struct {
		name    string
		sums    []byte
		signer  *openpgp.Entity
		down    bool
		major   int
		pin     ISO
		want    ISO
		wantErr bool
	}{
		{name: "pin needs no network", down: true, pin: ISO{"proxmox-ve_9.1-1.iso", shaA}, want: ISO{"proxmox-ve_9.1-1.iso", shaA}},
		{name: "newest signed release", sums: newer, signer: k.release, want: ISO{"proxmox-ve_9.9-1.iso", shaB}},
		{name: "unsigned list is ignored", sums: newer, signer: k.other, want: Fallback},
		{name: "unreachable", down: true, want: Fallback},
		{name: "never below the fallback", sums: older, signer: k.release, want: Fallback},
		{name: "fallback of another major", down: true, major: 10, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case tc.down:
					w.WriteHeader(http.StatusForbidden)
				case r.URL.Path == "/iso/SHA256SUMS":
					_, _ = w.Write(tc.sums)
				case r.URL.Path == "/iso/SHA256SUMS.asc":
					_, _ = w.Write(sign(t, tc.sums, tc.signer))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			major := 9
			if tc.major != 0 {
				major = tc.major
			}
			r := Resolver{BaseURL: srv.URL + "/iso/", Major: major, Keyring: k.keyring, Pin: tc.pin, HTTP: srv.Client(),
				Log: func(string, ...any) {}}
			got, err := r.Resolve(context.Background())
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %+v %v, want %+v", got, err, tc.want)
			}
		})
	}
}
