// Package release picks the stock Proxmox VE ISO: an explicit pin, else
// the newest release listed in Proxmox's signed SHA256SUMS, else the last
// release known to this code.
package release

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/benschwarz1982/proxmox-fleet-provisioning/go/internal/config"
	"github.com/benschwarz1982/proxmox-fleet-provisioning/go/internal/httpx"
)

// ISO is a stock ISO and its expected SHA-256.
type ISO struct {
	Name   string
	SHA256 string
}

// Version is the release part of the name, e.g. "9.3-1".
func (i ISO) Version() string {
	return strings.TrimSuffix(strings.TrimPrefix(i.Name, "proxmox-ve_"), ".iso")
}

// Fallback is the last known release. It is used when SHA256SUMS cannot be
// fetched or verified (e.g. enterprise.proxmox.com blocking cloud IP
// ranges), so a run still has a verified target. Bump both together.
var Fallback = ISO{
	Name:   "proxmox-ve_9.3-1.iso",
	SHA256: "cc4fc97b9ac3a5712ad5b665195753571923a18e11f5c2ebb113fdc29a50bd36",
}

const maxSumsBytes = 1 << 20

var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// version parses name into (major, minor, revision).
func version(name string) ([3]int, bool) {
	m := config.ISONameRE.FindStringSubmatch(name)
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, false
		}
		v[i] = n
	}
	return v, true
}

func less(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// Latest returns the newest amd64 proxmox-ve_<major>.x-y.iso listed in a
// SHA256SUMS file. arm64 and other variants don't match the name pattern.
func Latest(sums []byte, major int) (ISO, bool) {
	var best ISO
	var bestV [3]int
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		digest, name := strings.ToLower(f[0]), strings.TrimPrefix(f[1], "*")
		v, ok := version(name)
		if !ok || v[0] != major || !sha256RE.MatchString(digest) {
			continue
		}
		if best.Name == "" || less(bestV, v) {
			best, bestV = ISO{Name: name, SHA256: digest}, v
		}
	}
	return best, best.Name != ""
}

// ReadKeyring loads an OpenPGP keyring, binary (.gpg) or armored (.asc).
func ReadKeyring(path string) (openpgp.EntityList, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	keys, err := openpgp.ReadKeyRing(bytes.NewReader(data))
	if err != nil {
		keys, err = openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return keys, nil
}

// Verify checks an armored detached signature. Proxmox signs SHA256SUMS
// with several release keys: signatures by keys outside the keyring are
// skipped, every other one must be valid (not expired, not made by an
// expired or revoked key), and at least one must exist.
func Verify(keyring openpgp.EntityList, data, signature []byte) error {
	block, err := armor.Decode(bytes.NewReader(signature))
	if err != nil {
		return err
	}
	if block.Type != openpgp.SignatureType {
		return fmt.Errorf("unexpected armor type %q", block.Type)
	}
	packets := packet.NewReader(block.Body)
	trusted := 0
	for {
		p, err := packets.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		sig, ok := p.(*packet.Signature)
		if !ok {
			return errors.New("signature contains a non-signature packet")
		}
		var one bytes.Buffer
		if err := sig.Serialize(&one); err != nil {
			return err
		}
		_, err = openpgp.CheckDetachedSignature(keyring, bytes.NewReader(data), &one, nil)
		switch {
		case errors.Is(err, pgperrors.ErrUnknownIssuer):
			continue // co-signer outside the keyring
		case err != nil:
			return err
		}
		trusted++
	}
	if trusted == 0 {
		return pgperrors.ErrUnknownIssuer
	}
	return nil
}

// Resolver decides which stock ISO a run uses.
type Resolver struct {
	BaseURL string // ends with "/"
	Major   int
	Keyring string
	Pin     ISO // optional
	HTTP    *http.Client
	Log     func(format string, args ...any)
}

// Resolve returns the pinned ISO, else the newest signed release, else
// Fallback. A stale but signed list never downgrades below Fallback.
func (r Resolver) Resolve(ctx context.Context) (ISO, error) {
	if r.Pin.Name != "" {
		r.Log("Using pinned stock ISO %s (PROXMOX_ISO_NAME/PROXMOX_ISO_SHA256).", r.Pin.Name)
		return r.Pin, nil
	}
	sumsURL := r.BaseURL + "SHA256SUMS"
	found, err := r.fromSums(ctx, sumsURL)
	if ctx.Err() != nil {
		return ISO{}, ctx.Err()
	}
	if err != nil {
		r.Log("WARNING: %v", err)
	}
	fb, _ := version(Fallback.Name)
	if found.Name != "" {
		if v, _ := version(found.Name); fb[0] == r.Major && less(v, fb) {
			r.Log("WARNING: %s only lists %s, older than the known %s - using the latter.", sumsURL, found.Name, Fallback.Name)
			return Fallback, nil
		}
		r.Log("Latest Proxmox VE %d release: %s", r.Major, found.Name)
		return found, nil
	}
	if fb[0] != r.Major {
		return ISO{}, fmt.Errorf("no Proxmox VE %d release found online and the fallback %s is a different major", r.Major, Fallback.Name)
	}
	r.Log("WARNING: no Proxmox VE %d release found online - falling back to %s.", r.Major, Fallback.Name)
	return Fallback, nil
}

// fromSums fetches and verifies SHA256SUMS. It is the trust anchor for the
// ISO, so it is fetched with TLS verification and its signature is checked.
func (r Resolver) fromSums(ctx context.Context, sumsURL string) (ISO, error) {
	keyring, err := ReadKeyring(r.Keyring)
	if err != nil {
		return ISO{}, err
	}
	sums, err := r.fetch(ctx, sumsURL)
	if err != nil {
		return ISO{}, err
	}
	sig, err := r.fetch(ctx, sumsURL+".asc")
	if err != nil {
		return ISO{}, err
	}
	if err := Verify(keyring, sums, sig); err != nil {
		return ISO{}, fmt.Errorf("%s has no valid signature from %s (%w) - ignoring it", sumsURL, r.Keyring, err)
	}
	found, ok := Latest(sums, r.Major)
	if !ok {
		return ISO{}, fmt.Errorf("%s lists no Proxmox VE %d ISO", sumsURL, r.Major)
	}
	return found, nil
}

func (r Resolver) fetch(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not fetch %s: %w", url, httpx.Redact(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("could not fetch %s: HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSumsBytes+1))
	if err != nil {
		return nil, fmt.Errorf("could not fetch %s: %w", url, err)
	}
	if len(data) > maxSumsBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, maxSumsBytes)
	}
	return data, nil
}
