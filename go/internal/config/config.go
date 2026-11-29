// Package config reads and validates the provisioning settings. All of
// them come from environment variables (CI variables and secrets); nothing
// server-specific lives in the repository.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Config holds one provisioning run.
type Config struct {
	// Per run.
	Hostname string
	StaticIP string // CIDR
	ILOURL   string
	NICIndex int

	// Fleet-wide.
	ILOUser        string
	ILOPassword    string
	RootPassword   string
	Gateway        string
	DNS            string
	Domain         string
	Mailto         string
	StorageAccount string
	SASToken       string // without leading "?"

	// Optional, with defaults.
	ISOBaseURL string // ends with "/"
	Major      int
	ISOName    string // pin, set together with ISOSHA256
	ISOSHA256  string
	Keyring    string
	Container  string
	Timezone   string
	Keyboard   string
	Country    string
	DiskModel  string
}

// FQDN of the server.
func (c *Config) FQDN() string { return c.Hostname + "." + c.Domain }

// IP is StaticIP without the prefix length.
func (c *Config) IP() string { ip, _, _ := strings.Cut(c.StaticIP, "/"); return ip }

// Defaults used when the variable is unset or empty.
const (
	DefaultISOBaseURL = "https://enterprise.proxmox.com/iso/"
	DefaultMajor      = 9
	DefaultKeyring    = "/usr/share/keyrings/proxmox-release-trixie.gpg"
	DefaultContainer  = "iso"
	DefaultTimezone   = "Europe/Zurich"
	DefaultKeyboard   = "de-ch"
	DefaultCountry    = "ch"
	DefaultDiskModel  = "Samsung SSD 870 QVO 1TB"
	DefaultNICIndex   = 1
)

// ISONameRE matches an amd64 stock ISO name: proxmox-ve_<major>.<minor>-<rev>.iso.
var ISONameRE = regexp.MustCompile(`^proxmox-ve_(\d+)\.(\d+)-(\d+)\.iso$`)

var (
	hostnameRE  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	accountRE   = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	containerRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	sha256RE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Load reads the configuration through getenv (os.Getenv in production).
// It reports every missing or invalid setting at once.
func Load(getenv func(string) string) (*Config, error) {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	required := func(name, example string) string {
		v := getenv(name)
		if v == "" {
			if example != "" {
				fail("%s is not set (e.g. %s)", name, example)
			} else {
				fail("%s is not set", name)
			}
		}
		return v
	}
	optional := func(name, def string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return def
	}

	c := &Config{
		Hostname:       required("PVE_HOSTNAME", "pve-node15"),
		StaticIP:       required("PVE_STATIC_IP", "192.0.2.35/24"),
		ILOURL:         required("ILO_URL", "https://ilo.example.com:4415"),
		ILOUser:        required("ILO_USER", "ilo-admin"),
		ILOPassword:    required("ILO_PASSWORD", ""),
		RootPassword:   required("PVE_ROOT_PASSWORD", ""),
		Gateway:        required("PVE_GATEWAY", "192.0.2.1"),
		DNS:            required("PVE_DNS", "198.51.100.10"),
		Domain:         required("PVE_DOMAIN", "example.internal"),
		Mailto:         required("PVE_MAILTO", "admin@example.internal"),
		StorageAccount: required("AZURE_STORAGE_ACCOUNT", ""),
		SASToken:       strings.TrimPrefix(required("AZURE_SAS_TOKEN", ""), "?"),

		Container: optional("AZURE_CONTAINER", DefaultContainer),
		Timezone:  optional("PVE_TIMEZONE", DefaultTimezone),
		Keyboard:  optional("PVE_KEYBOARD", DefaultKeyboard),
		Country:   optional("PVE_COUNTRY", DefaultCountry),
		DiskModel: optional("PVE_DISK_MODEL", DefaultDiskModel),
	}

	if c.Hostname != "" && !hostnameRE.MatchString(c.Hostname) {
		fail("PVE_HOSTNAME must be a host name label (letters, digits, hyphens), got %q", c.Hostname)
	}
	if c.StaticIP != "" {
		if _, err := netip.ParsePrefix(c.StaticIP); err != nil {
			fail("PVE_STATIC_IP must be an IP address in CIDR notation, got %q", c.StaticIP)
		}
	}
	for name, v := range map[string]string{"PVE_GATEWAY": c.Gateway, "PVE_DNS": c.DNS} {
		if _, err := netip.ParseAddr(v); v != "" && err != nil {
			fail("%s must be an IP address, got %q", name, v)
		}
	}
	if getenv("AZURE_SAS_TOKEN") != "" {
		if err := checkSAS(c.SASToken); err != nil {
			fail("AZURE_SAS_TOKEN %v - use the token exactly as \"az storage container generate-sas\" prints it", err)
		}
	}
	if c.StorageAccount != "" && !accountRE.MatchString(c.StorageAccount) {
		fail("AZURE_STORAGE_ACCOUNT must be 3-24 lowercase letters or digits")
	}
	if !containerRE.MatchString(c.Container) || len(c.Container) < 3 || len(c.Container) > 63 {
		fail("AZURE_CONTAINER must be a valid blob container name, got %q", c.Container)
	}

	// Root password: root-password-hashed bypasses the installer's own
	// checks (at least 8 characters), and it must fit on one line.
	if pw := c.RootPassword; pw != "" && (strings.ContainsAny(pw, "\r\n") || len(pw) < 8 || len(pw) > 256) {
		fail("PVE_ROOT_PASSWORD must be a single line of 8-256 bytes")
	}

	// The iLO password goes out with the first request: HTTPS only.
	var iloPort int
	if c.ILOURL != "" {
		u, err := url.Parse(c.ILOURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
			fail("ILO_URL must be https://<host>[:<port>] without path, got %q", c.ILOURL)
		} else {
			c.ILOURL = "https://" + u.Host
			iloPort = 443
			if p := u.Port(); p != "" {
				iloPort, _ = strconv.Atoi(p)
			}
		}
	}

	// ILO_BLOCKED_PORTS lists iLO ports that must never be provisioned,
	// e.g. a storage system behind the same iLO host. Compared as numbers,
	// so ":44110" never matches "4411".
	for e := range strings.SplitSeq(getenv("ILO_BLOCKED_PORTS"), ",") {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		p, err := strconv.Atoi(e)
		if err != nil || p < 1 || p > 65535 {
			fail("ILO_BLOCKED_PORTS must be a comma-separated list of port numbers, got %q", getenv("ILO_BLOCKED_PORTS"))
			break
		}
		if p == iloPort {
			fail("ILO_URL targets port %d, which is listed in ILO_BLOCKED_PORTS - refusing to run", p)
		}
	}

	errs = append(errs, c.loadRelease(getenv)...)
	c.NICIndex = DefaultNICIndex
	if v := getenv("PVE_NIC_INDEX"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			fail("PVE_NIC_INDEX must be a positive number, got %q", v)
		}
		c.NICIndex = n
	}

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return c, nil
}

// LoadRelease reads only the settings that pick the stock ISO (used by
// "pvefleetctl release", which needs no server or secrets).
func LoadRelease(getenv func(string) string) (*Config, error) {
	c := &Config{}
	if err := errors.Join(c.loadRelease(getenv)...); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) loadRelease(getenv func(string) string) []error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	c.ISOBaseURL = strings.TrimRight(getenv("PROXMOX_ISO_BASE_URL"), "/") + "/"
	if c.ISOBaseURL == "/" {
		c.ISOBaseURL = DefaultISOBaseURL
	}
	c.ISOName = getenv("PROXMOX_ISO_NAME")
	c.ISOSHA256 = strings.ToLower(getenv("PROXMOX_ISO_SHA256"))
	c.Keyring = getenv("PROXMOX_KEYRING")
	if c.Keyring == "" {
		c.Keyring = DefaultKeyring
	}
	if u, err := url.Parse(c.ISOBaseURL); err != nil || u.Scheme != "https" || u.Hostname() == "" {
		fail("PROXMOX_ISO_BASE_URL must be an https:// URL, got %q", c.ISOBaseURL)
	}
	c.Major = DefaultMajor
	if v := getenv("PROXMOX_MAJOR"); v != "" {
		m, err := strconv.Atoi(v)
		if err != nil || m < 1 {
			fail("PROXMOX_MAJOR must be a positive number, got %q", v)
		}
		c.Major = m
	}
	// Optional pin: both or neither.
	switch {
	case (c.ISOName == "") != (c.ISOSHA256 == ""):
		fail("PROXMOX_ISO_NAME and PROXMOX_ISO_SHA256 must be set together (or neither)")
	case c.ISOName != "":
		m := ISONameRE.FindStringSubmatch(c.ISOName)
		if m == nil || m[1] != strconv.Itoa(c.Major) || !sha256RE.MatchString(c.ISOSHA256) {
			fail("PROXMOX_ISO_NAME/PROXMOX_ISO_SHA256 must be an amd64 proxmox-ve_%d.x-y.iso and a 64-hex SHA-256", c.Major)
		}
	}
	return errs
}

// checkSAS catches tokens that were mangled while copying them: Azure only
// answers those with a bare 403 after the ISO has been downloaded. Errors
// name fields, never values (logs may be public).
func checkSAS(token string) error {
	if token == "" {
		return errors.New("is empty")
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '"' || r == '\'' }) {
		return errors.New("must not contain whitespace, control characters or quotes")
	}
	q, err := url.ParseQuery(token)
	if err != nil {
		return errors.New("is not a valid query string")
	}
	for k, v := range q {
		if len(v) > 1 {
			return fmt.Errorf("sets %q twice", k)
		}
	}
	// Fields with a fixed syntax never contain "=": one that does got an
	// extra prefix, e.g. "sv=se=...".
	for _, k := range []string{"se", "sp", "sv", "sr", "spr", "st"} {
		if strings.Contains(q.Get(k), "=") {
			return fmt.Errorf("has a malformed %q (an extra prefix like \"sv=se=...\"?)", k)
		}
	}
	for _, k := range []string{"sig", "sv"} {
		if q.Get(k) == "" {
			return fmt.Errorf("lacks %q", k)
		}
	}
	// A stored access policy (si) may supply expiry and permissions.
	if q.Get("si") == "" {
		if q.Get("se") == "" {
			return errors.New(`lacks "se"`)
		}
		if !strings.ContainsAny(q.Get("sp"), "cw") {
			return errors.New("needs the create or write permission")
		}
	}
	return nil
}
