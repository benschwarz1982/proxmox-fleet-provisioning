// Package answer renders the Proxmox auto-install answer file and derives
// the content-addressed name of the per-host ISO.
package answer

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

//go:embed answer.toml.tmpl
var template string

// Values are the placeholders of answer.toml.tmpl.
type Values struct {
	Keyboard, Country, FQDN, Mailto, Timezone string
	RootPasswordHashed                        string
	CIDR, DNS, Gateway                        string
	MACFilter                                 string
	DiskModel                                 string // as configured; spaces become underscores
}

// Render fills the template. Values are escaped as TOML basic strings.
func Render(v Values) (string, error) {
	vars := map[string]string{
		"PVE_KEYBOARD":             v.Keyboard,
		"PVE_COUNTRY":              v.Country,
		"FQDN":                     v.FQDN,
		"PVE_MAILTO":               v.Mailto,
		"PVE_TIMEZONE":             v.Timezone,
		"PVE_ROOT_PASSWORD_HASHED": v.RootPasswordHashed,
		"PVE_STATIC_IP":            v.CIDR,
		"PVE_DNS":                  v.DNS,
		"PVE_GATEWAY":              v.Gateway,
		"MAC_FILTER":               v.MACFilter,
		// udev's ID_MODEL, which the filter matches, has underscores for
		// spaces: "Samsung SSD 870 QVO 1TB" is "Samsung_SSD_870_QVO_1TB".
		"PVE_DISK_MODEL": strings.ReplaceAll(v.DiskModel, " ", "_"),
	}
	var missing []string
	out := os.Expand(template, func(name string) string {
		val, ok := vars[name]
		if !ok {
			missing = append(missing, name)
		}
		return escape(val)
	})
	if missing != nil {
		return "", fmt.Errorf("answer template uses unknown placeholders %v", missing)
	}
	return out, nil
}

func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ISOName is the blob name of the per-host ISO: the release is visible in
// the name, and the hash covers the stock ISO's SHA-256 and the rendered
// answer file, so any config or release change yields a new name.
func ISOName(hostname, version, stockSHA256, answerTOML string) string {
	sum := sha256.Sum256([]byte(stockSHA256 + "\n" + answerTOML))
	return fmt.Sprintf("%s-pve%s-%s.iso", hostname, version, hex.EncodeToString(sum[:])[:16])
}
