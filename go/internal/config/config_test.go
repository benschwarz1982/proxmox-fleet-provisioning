package config

import (
	"strings"
	"testing"
)

func env(overrides map[string]string) func(string) string {
	base := map[string]string{
		"PVE_HOSTNAME": "pve-node14", "PVE_STATIC_IP": "192.0.2.34/24", "ILO_URL": "https://ilo.example.com:4414",
		"ILO_USER": "admin", "ILO_PASSWORD": "ilo-pw", "PVE_ROOT_PASSWORD": "correct horse",
		"PVE_GATEWAY": "192.0.2.1", "PVE_DNS": "198.51.100.10", "PVE_DOMAIN": "example.internal",
		"PVE_MAILTO": "admin@example.internal", "AZURE_STORAGE_ACCOUNT": "stisos", "AZURE_SAS_TOKEN": "?se=2027-05-31&sp=cw&spr=https&sv=2026-04-06&sr=c&sig=abc%2Bdef%3D",
	}
	for k, v := range overrides {
		base[k] = v
	}
	return func(k string) string { return base[k] }
}

func TestDefaults(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.ISOBaseURL != DefaultISOBaseURL || c.Major != 9 || c.Keyring != DefaultKeyring || c.Container != "iso" ||
		c.Timezone != "Europe/Zurich" || c.Keyboard != "de-ch" || c.Country != "ch" || c.NICIndex != 1 ||
		c.DiskModel != "Samsung SSD 870 QVO 1TB" || c.ISOName != "" || c.SASToken != "se=2027-05-31&sp=cw&spr=https&sv=2026-04-06&sr=c&sig=abc%2Bdef%3D" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.FQDN() != "pve-node14.example.internal" || c.IP() != "192.0.2.34" || c.ILOURL != "https://ilo.example.com:4414" {
		t.Fatalf("derived values: %s %s %s", c.FQDN(), c.IP(), c.ILOURL)
	}
}

func TestRequired(t *testing.T) {
	for _, name := range []string{"PVE_HOSTNAME", "PVE_STATIC_IP", "ILO_URL", "ILO_USER", "ILO_PASSWORD", "PVE_ROOT_PASSWORD",
		"PVE_GATEWAY", "PVE_DNS", "PVE_DOMAIN", "PVE_MAILTO", "AZURE_STORAGE_ACCOUNT", "AZURE_SAS_TOKEN"} {
		if _, err := Load(env(map[string]string{name: ""})); err == nil || !strings.Contains(err.Error(), name+" is not set") {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// All problems at once.
	_, err := Load(func(string) string { return "" })
	if err == nil || strings.Count(err.Error(), "is not set") != 12 {
		t.Fatalf("want all 12 missing settings, got %v", err)
	}
}

func TestInvalid(t *testing.T) {
	for _, tc := range []map[string]string{
		{"ILO_URL": "http://ilo.example.com"},
		{"ILO_URL": "https:/ilo.example.com"},
		{"ILO_URL": "https://ilo.example.com/redfish"},
		{"ILO_URL": "https://user@ilo.example.com"},
		{"ILO_URL": "https://ilo.example.com:4411", "ILO_BLOCKED_PORTS": "4410, 4411"},
		{"ILO_URL": "https://ilo.example.com", "ILO_BLOCKED_PORTS": "443"},
		{"ILO_BLOCKED_PORTS": "44a"},
		{"ILO_BLOCKED_PORTS": "70000"},
		{"PVE_ROOT_PASSWORD": "short"},
		{"PVE_ROOT_PASSWORD": "two\nlines!"},
		{"PVE_ROOT_PASSWORD": strings.Repeat("x", 257)},
		{"PVE_HOSTNAME": "pve_node14"},
		{"PVE_HOSTNAME": "pve/../x"},
		{"PVE_STATIC_IP": "192.0.2.34"},
		{"PVE_GATEWAY": "gateway"},
		{"AZURE_STORAGE_ACCOUNT": "Bad-Name"},
		{"AZURE_CONTAINER": "a/b"},
		{"AZURE_CONTAINER": "a--b"},
		{"AZURE_CONTAINER": "ab"},
		{"AZURE_CONTAINER": strings.Repeat("a", 64)},
		{"AZURE_SAS_TOKEN": "sv=x&sig=y z"},
		{"AZURE_SAS_TOKEN": "?"},
		{"AZURE_SAS_TOKEN": "sv=se=2027-05-31&sp=cw&spr=https&sv=2026-04-06&sr=c&sig=abc"},
		{"AZURE_SAS_TOKEN": "se=2027-05-31&sp=cw&sv=2026-04-06&sr=c"},
		{"AZURE_SAS_TOKEN": "se=2027-05-31&sp=r&sv=2026-04-06&sr=c&sig=abc"},
		{"AZURE_SAS_TOKEN": `"se=2027-05-31&sp=cw&sv=2026-04-06&sr=c&sig=abc"`},
		{"PROXMOX_ISO_BASE_URL": "http://mirror.example/iso"},
		{"PROXMOX_MAJOR": "nine"},
		{"PVE_NIC_INDEX": "0"},
		{"PROXMOX_ISO_NAME": "proxmox-ve_9.3-1.iso"},
		{"PROXMOX_ISO_SHA256": strings.Repeat("a", 64)},
		{"PROXMOX_ISO_NAME": "proxmox-ve_8.4-1.iso", "PROXMOX_ISO_SHA256": strings.Repeat("a", 64)},
		{"PROXMOX_ISO_NAME": "proxmox-ve_9.3-1-arm64.iso", "PROXMOX_ISO_SHA256": strings.Repeat("a", 64)},
		{"PROXMOX_ISO_NAME": "proxmox-ve_9.3-1.iso", "PROXMOX_ISO_SHA256": "abc"},
	} {
		if _, err := Load(env(tc)); err == nil {
			t.Errorf("%v: want an error", tc)
		}
	}
}

func TestAccepted(t *testing.T) {
	for _, tc := range []map[string]string{
		{"ILO_URL": "https://ilo.example.com:44110", "ILO_BLOCKED_PORTS": "4411"},
		{"ILO_URL": "https://ilo.example.com/", "ILO_BLOCKED_PORTS": " "},
		{"PVE_ROOT_PASSWORD": strings.Repeat("x", 256)},
		{"PROXMOX_ISO_BASE_URL": "https://mirror.example/iso"},
		{"AZURE_CONTAINER": "a-b"},
		{"AZURE_SAS_TOKEN": "se=2027-05-31&sp=w&sv=2026-04-06&sr=c&rscc=max-age%3D3600&sig=a%2Fb%3D"},
		{"AZURE_SAS_TOKEN": "si=policy&sv=2026-04-06&sr=c&sig=abc"},
		{"AZURE_CONTAINER": strings.Repeat("a", 63)},
	} {
		if _, err := Load(env(tc)); err != nil {
			t.Errorf("%v: %v", tc, err)
		}
	}
}

func TestPin(t *testing.T) {
	c, err := Load(env(map[string]string{"PROXMOX_ISO_NAME": "proxmox-ve_9.3-1.iso", "PROXMOX_ISO_SHA256": strings.Repeat("A", 64)}))
	if err != nil {
		t.Fatal(err)
	}
	if c.ISOSHA256 != strings.Repeat("a", 64) {
		t.Fatal("checksum must be lower-cased")
	}
	if c, err := Load(env(map[string]string{"PROXMOX_ISO_BASE_URL": "https://mirror.example/iso"})); err != nil || c.ISOBaseURL != "https://mirror.example/iso/" {
		t.Fatalf("base URL: %v %v", c, err)
	}
}

func TestLoadRelease(t *testing.T) {
	// Unrelated provisioning settings play no role.
	c, err := LoadRelease(func(k string) string {
		return map[string]string{"PROXMOX_MAJOR": "9", "ILO_BLOCKED_PORTS": "443", "ILO_URL": "garbage"}[k]
	})
	if err != nil || c.Major != 9 || c.ISOBaseURL != DefaultISOBaseURL || c.Keyring != DefaultKeyring {
		t.Fatalf("%+v %v", c, err)
	}
}
