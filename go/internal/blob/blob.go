// Package blob stores ISOs in an Azure Blob container (anonymous read, SAS
// token for writes) and streams large downloads.
package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/httpx"
)

// Store is one container.
type Store struct {
	// Endpoint is https://<account>.blob.core.windows.net (overridable in tests).
	Endpoint  string
	Container string
	SASToken  string // without leading "?"
	HTTP      *http.Client
	Log       func(format string, args ...any)
}

// IdleTimeout aborts a transfer that makes no progress for this long.
const IdleTimeout = 5 * time.Minute

// NewHTTPClient is meant for multi-GB transfers: no overall timeout, but a
// connection that stalls for IdleTimeout fails. With followRedirects false
// (signed Blob requests) redirects are not followed; otherwise only to
// https:// URLs.
func NewHTTPClient(followRedirects bool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &idleConn{Conn: c}, nil
	}
	tr.ResponseHeaderTimeout = IdleTimeout
	check := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if followRedirects {
		check = func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) >= 10 {
				return errors.New("refusing redirect to a non-https URL or after 10 redirects")
			}
			return nil
		}
	}
	return &http.Client{Transport: tr, CheckRedirect: check}
}

// idleConn moves the deadline forward on every read and write.
type idleConn struct{ net.Conn }

func (c *idleConn) Read(b []byte) (int, error) {
	_ = c.SetDeadline(time.Now().Add(IdleTimeout))
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	_ = c.SetDeadline(time.Now().Add(IdleTimeout))
	return c.Conn.Write(b)
}

// URL is the anonymous download URL of name. It is never logged: the custom
// ISOs carry the root password hash.
func (s Store) URL(name string) string { return s.Endpoint + "/" + s.Container + "/" + name }

// Exists reports whether name can be read anonymously.
func (s Store) Exists(ctx context.Context, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.URL(name), nil)
	if err != nil {
		return false
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode <= 299
}

// Upload stores the file at path as block blob name (single Put Blob,
// streamed from disk). label describes the blob in errors: neither the
// name (an anonymous download link) nor the SAS token is ever printed.
func (s Store) Upload(ctx context.Context, name, label, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	body := &progressReader{r: f, total: st.Size(), log: s.Log}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.URL(name)+"?"+s.SASToken, body)
	if err != nil {
		return fmt.Errorf("upload of %s: invalid blob URL (check AZURE_SAS_TOKEN)", label)
	}
	req.ContentLength = st.Size()
	req.Header.Set("x-ms-blob-type", "BlockBlob")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("upload of %s failed: %w", label, httpx.Redact(err))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := fmt.Sprintf("upload of %s failed: HTTP %d %s", label, resp.StatusCode, resp.Header.Get("x-ms-error-code"))
		if resp.StatusCode == http.StatusForbidden {
			msg += " - check AZURE_SAS_TOKEN (exactly as az printed it, permissions create+write, not expired, " +
				"signed with a current key of AZURE_STORAGE_ACCOUNT)"
		}
		return errors.New(strings.TrimSpace(msg))
	}
	return nil
}

// Download streams url to dest and returns the file's SHA-256 (hex).
// label names the source in errors instead of the URL.
func Download(ctx context.Context, client *http.Client, url, dest, label string, log func(string, ...any)) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("download from %s: invalid URL", label)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download from %s failed: %w", label, httpx.Redact(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download from %s failed: HTTP %d", label, resp.StatusCode)
	}
	f, err := os.Create(dest)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), &progressReader{r: resp.Body, total: resp.ContentLength, log: log})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("download from %s failed: %w", label, httpx.Redact(err))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// progressReader logs every 10 % of a transfer of known size.
type progressReader struct {
	r           io.Reader
	done, total int64
	last        int64
	log         func(string, ...any)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.total > 0 && p.log != nil {
		if pct := p.done * 100 / p.total / 10 * 10; pct > p.last {
			p.last = pct
			p.log("  %d%%", pct)
		}
	}
	return n, err
}
