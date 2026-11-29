// Package cryptpw computes SHA-512-crypt ($6$) password hashes, the format
// of the auto-installer's root-password-hashed.
package cryptpw

import (
	"crypto/sha256"
	"crypto/sha512"
	"strings"
)

const alphabet = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// RootPasswordHash hashes the root password with a salt derived from the
// host name. A random salt would change the answer file - and with it the
// content-addressed ISO name - on every run. The salt is still unique per
// server and independent of the password, so it reveals nothing about it.
func RootPasswordHash(password, hostname string) string {
	digest := sha256.Sum256([]byte("pve-root-salt:" + hostname))
	salt := make([]byte, 16)
	for i, b := range digest[:16] {
		salt[i] = alphabet[b%64]
	}
	return SHA512Crypt(password, string(salt))
}

// SHA512Crypt implements SHA-512-crypt with the default 5000 rounds, as
// "openssl passwd -6" and glibc crypt(3) do (Drepper's specification).
// Salts longer than 16 characters are truncated, as there.
func SHA512Crypt(password, salt string) string {
	const rounds = 5000
	if len(salt) > 16 {
		salt = salt[:16]
	}
	pw, s := []byte(password), []byte(salt)

	alt := sha512.New()
	alt.Write(pw)
	alt.Write(s)
	alt.Write(pw)
	b := alt.Sum(nil)

	a := sha512.New()
	a.Write(pw)
	a.Write(s)
	n := len(pw)
	for ; n > 64; n -= 64 {
		a.Write(b)
	}
	a.Write(b[:n])
	for n = len(pw); n > 0; n >>= 1 {
		if n&1 != 0 {
			a.Write(b)
		} else {
			a.Write(pw)
		}
	}
	c := a.Sum(nil)

	dp := sha512.New()
	for range len(pw) {
		dp.Write(pw)
	}
	p := repeat(dp.Sum(nil), len(pw))

	ds := sha512.New()
	for range 16 + int(c[0]) {
		ds.Write(s)
	}
	sb := repeat(ds.Sum(nil), len(s))

	for i := range rounds {
		h := sha512.New()
		if i&1 != 0 {
			h.Write(p)
		} else {
			h.Write(c)
		}
		if i%3 != 0 {
			h.Write(sb)
		}
		if i%7 != 0 {
			h.Write(p)
		}
		if i&1 != 0 {
			h.Write(c)
		} else {
			h.Write(p)
		}
		c = h.Sum(nil)
	}

	var out strings.Builder
	out.WriteString("$6$" + salt + "$")
	enc := func(b2, b1, b0 byte, n int) {
		w := uint(b2)<<16 | uint(b1)<<8 | uint(b0)
		for range n {
			out.WriteByte(alphabet[w&0x3f])
			w >>= 6
		}
	}
	for _, t := range [...][3]int{
		{0, 21, 42}, {22, 43, 1}, {44, 2, 23}, {3, 24, 45}, {25, 46, 4}, {47, 5, 26}, {6, 27, 48},
		{28, 49, 7}, {50, 8, 29}, {9, 30, 51}, {31, 52, 10}, {53, 11, 32}, {12, 33, 54}, {34, 55, 13},
		{56, 14, 35}, {15, 36, 57}, {37, 58, 16}, {59, 17, 38}, {18, 39, 60}, {40, 61, 19}, {62, 20, 41},
	} {
		enc(c[t[0]], c[t[1]], c[t[2]], 4)
	}
	enc(0, 0, c[63], 2)
	return out.String()
}

// repeat fills n bytes by repeating digest (the P and S sequences).
func repeat(digest []byte, n int) []byte {
	out := make([]byte, 0, n)
	for len(out) < n {
		out = append(out, digest[:min(len(digest), n-len(out))]...)
	}
	return out
}
