package answer

import (
	"strings"
	"testing"
)

func sample() Values {
	return Values{
		Keyboard: "de-ch", Country: "ch", FQDN: "pve-node14.example.internal", Mailto: "admin@example.internal",
		Timezone:           "Europe/Zurich",
		RootPasswordHashed: "$6$w0x4TEV95luCNxcx$zPN7FcThJjB.jHkdKDnpUFJ8S7./li48QalBTbbKlNiZgLP4mxE/PjhzVViSSFsoxXLZ/xOILwFogBsFUKczI/",
		CIDR:               "192.0.2.34/24", DNS: "198.51.100.10", Gateway: "192.0.2.1",
		MACFilter: "*b47af1000001", DiskModel: "Samsung SSD 870 QVO 1TB",
	}
}

func TestRenderMatchesFormerImplementation(t *testing.T) {
	out, err := Render(sample())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`fqdn = "pve-node14.example.internal"`, `filter.ID_MODEL = "Samsung_SSD_870_QVO_1TB"`, `root-password-hashed = "$6$w0x4`, `cidr = "192.0.2.34/24"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	// Same name as the Python version produced: cached ISOs stay valid.
	if got := ISOName("pve-node14", "9.3-1", strings.Repeat("a", 64), out); got != "pve-node14-pve9.3-1-11419e51c484b4f1.iso" {
		t.Fatalf("ISOName = %s", got)
	}
}

func TestRenderEscapes(t *testing.T) {
	v := sample()
	v.Mailto = `a"b\c` + "\n"
	out, err := Render(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `mailto = "a\"b\\c\u000A"`) {
		t.Fatalf("not escaped:\n%s", out)
	}
}

func TestISONameChangesWithInputs(t *testing.T) {
	base := ISOName("h", "9.3-1", "a", "x")
	for _, other := range []string{ISOName("h", "9.3-1", "b", "x"), ISOName("h", "9.3-1", "a", "y"), ISOName("g", "9.3-1", "a", "x")} {
		if other == base {
			t.Fatal("ISO name must change with release, answer file and host")
		}
	}
}
