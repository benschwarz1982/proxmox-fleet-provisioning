package cryptpw

import (
	"os/exec"
	"strings"
	"testing"
)

func TestSHA512CryptSpecVectors(t *testing.T) {
	// The first is from Drepper's SHA-crypt specification, the others are
	// "openssl passwd -6" output (incl. salt truncation to 16 characters).
	for _, tc := range []struct{ pw, salt, want string }{
		{"Hello world!", "saltstring", "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"},
		{"we have a short salt string but not a short password", "short", "$6$short$qmfj2meTBr5G2EAGIJ4vjX7RpefsD4JzpEyTAeEUJdzdxlBS6pe8gdMHm5zFftaFSj/2p2bjBwyVS9ZhWpLZt."},
		{"a short string", "asaltof16chars..", "$6$asaltof16chars..$7wIk/EteoJQGBfqJAOUMMifjJMKtc0g/q26LZ1LzIFeDWeRqAWXowoRgGvReDapVsNtCUqmTLhtUyVznQej6P0"},
		{"the minimum number is still observed", "toolongsaltstringforthisvector", "$6$toolongsaltstrin$AGoeNORGgIOeq.6hZ9VFqH/wn6VXYiX4y7lVrpM8rB9FCPl94v8wConsqn.PMrVgmgvYrSTGkVZ0uulhn6i.50"},
	} {
		if got := SHA512Crypt(tc.pw, tc.salt); got != tc.want {
			t.Errorf("SHA512Crypt(%q, %q) = %s, want %s", tc.pw, tc.salt, got, tc.want)
		}
	}
}

func TestSHA512CryptMatchesOpenSSL(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl not installed")
	}
	for _, pw := range []string{"x", "correct horse battery", strings.Repeat("ä", 40), strings.Repeat("p", 130)} {
		cmd := exec.Command("openssl", "passwd", "-6", "-salt", "0123456789abcdef", "-stdin")
		cmd.Stdin = strings.NewReader(pw + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got, want := SHA512Crypt(pw, "0123456789abcdef"), strings.TrimSpace(string(out)); got != want {
			t.Errorf("password of %d bytes: got %s, openssl %s", len(pw), got, want)
		}
	}
}

func TestRootPasswordHash(t *testing.T) {
	// Same value as the former Python implementation, so ISOs cached on
	// Azure Blob stay valid.
	const want = "$6$w0x4TEV95luCNxcx$zPN7FcThJjB.jHkdKDnpUFJ8S7./li48QalBTbbKlNiZgLP4mxE/PjhzVViSSFsoxXLZ/xOILwFogBsFUKczI/"
	if got := RootPasswordHash("correct horse battery", "pve-node14"); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	salt := func(h string) string { return strings.Split(h, "$")[2] }
	a, b := RootPasswordHash("pw one!!", "pve-node14"), RootPasswordHash("pw two!!", "pve-node14")
	if salt(a) != salt(b) || a == b {
		t.Error("salt must depend on the host only, the hash on the password")
	}
	if salt(a) == salt(RootPasswordHash("pw one!!", "pve-node15")) {
		t.Error("salt must differ per host")
	}
}
