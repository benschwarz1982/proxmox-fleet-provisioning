// Package redfish is a minimal client for the HPE iLO 5 Redfish API.
package redfish

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/httpx"
)

// Paths used on iLO 5.
const (
	System        = "/redfish/v1/Systems/1/"
	BootOptions   = "/redfish/v1/Systems/1/BootOptions/"
	Reset         = "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset/"
	VirtualCD     = "/redfish/v1/Managers/1/VirtualMedia/2/"
	InsertMedia   = VirtualCD + "Actions/VirtualMedia.InsertMedia/"
	EjectMedia    = VirtualCD + "Actions/VirtualMedia.EjectMedia/"
	nicPathFormat = "/redfish/v1/Systems/1/EthernetInterfaces/%d/"
)

// NIC is the path of an EthernetInterfaces member.
func NIC(index int) string { return fmt.Sprintf(nicPathFormat, index) }

// Client talks to one iLO.
type Client struct {
	base, user, password string
	http                 *http.Client
}

// New returns a client for base (https://host[:port]). iLO uses a
// self-signed certificate, so it is not verified.
func New(base, user, password string) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	// iLO drops idle connections quickly, and a PATCH or POST on a dropped
	// keep-alive connection fails with EOF (Go only retries idempotent
	// requests). A fresh connection per request avoids that.
	tr.DisableKeepAlives = true
	return &Client{base: base, user: user, password: password, http: &http.Client{
		Transport: tr,
		Timeout:   20 * time.Second,
		// A redirect could take the credentials to another (e.g. blocked) port.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// StatusError is a non-2xx answer; MessageID is iLO's first message, e.g.
// "iLO.2.15.UnableToModifyDuringSystemPOST".
type StatusError struct {
	Method, Path string
	Status       int
	MessageID    string
}

func (e *StatusError) Error() string {
	msg := fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Status)
	if e.MessageID != "" {
		msg += " " + e.MessageID
	}
	return msg
}

// Do sends body (if not nil) as JSON and decodes a 2xx answer into out (if
// not nil). Non-2xx answers return a *StatusError.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.user, c.password)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, httpx.Redact(err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &StatusError{Method: method, Path: path, Status: resp.StatusCode, MessageID: MessageID(raw)}
	}
	if out == nil {
		return nil
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("%s %s: empty response", method, path)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// Get decodes path into out.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.Do(ctx, http.MethodGet, path, nil, out)
}

// Patch sends a partial update.
func (c *Client) Patch(ctx context.Context, path string, body any) error {
	return c.Do(ctx, http.MethodPatch, path, body, nil)
}

// Post triggers an action.
func (c *Client) Post(ctx context.Context, path string, body any) error {
	return c.Do(ctx, http.MethodPost, path, body, nil)
}

// MessageID returns the first MessageId of a Redfish error payload, or "".
func MessageID(raw []byte) string {
	var body struct {
		Error struct {
			Info []struct {
				MessageID string `json:"MessageId"`
			} `json:"@Message.ExtendedInfo"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &body) != nil || len(body.Error.Info) == 0 {
		return ""
	}
	return body.Error.Info[0].MessageID
}

// Boot is the Boot object of a ComputerSystem.
type Boot struct {
	OverrideEnabled string   `json:"BootSourceOverrideEnabled,omitempty"`
	OverrideTarget  string   `json:"BootSourceOverrideTarget,omitempty"`
	Order           []string `json:"BootOrder,omitempty"`
}

// ComputerSystem holds the fields used from Systems/1.
type ComputerSystem struct {
	Model      string `json:"Model"`
	PowerState string `json:"PowerState"`
	Boot       Boot   `json:"Boot"`
}

// BootOption is one BootOptions member.
type BootOption struct {
	Reference      string `json:"BootOptionReference"`
	UefiDevicePath string `json:"UefiDevicePath"`
}

// Collection lists member links.
type Collection struct {
	Members []struct {
		ID string `json:"@odata.id"`
	} `json:"Members"`
}

// VirtualMedia is the virtual CD/DVD slot.
type VirtualMedia struct {
	Inserted bool   `json:"Inserted"`
	Image    string `json:"Image"`
	// ConnectedVia is "Applet" while an iLO Remote Console holds the drive.
	ConnectedVia string `json:"ConnectedVia"`
}

// EthernetInterface holds the NIC's MAC.
type EthernetInterface struct {
	MACAddress string `json:"MACAddress"`
}
