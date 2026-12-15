// SPDX-License-Identifier: Apache-2.0

package server

import (
	"slices"
	"testing"
)

// TestCryptoPoliciesMatchRoadmap pins the algorithm lists to ROADMAP §7.6,
// in order: TestCryptoPolicies only checks that each name is safe, so a name
// dropped from a list, or the order changed, would pass it.
func TestCryptoPoliciesMatchRoadmap(t *testing.T) {
	t.Parallel()

	modernKEX := []string{"mlkem768x25519-sha256", "curve25519-sha256"}
	ciphers := []string{
		"chacha20-poly1305@openssh.com", "aes256-gcm@openssh.com", "aes128-gcm@openssh.com",
		"aes256-ctr", "aes128-ctr",
	}
	modernMACs := []string{"hmac-sha2-256-etm@openssh.com", "hmac-sha2-512-etm@openssh.com"}
	want := map[string]algorithms{
		PolicyModern: {kex: modernKEX, ciphers: ciphers, macs: modernMACs},
		PolicyCompat: {
			kex: append(slices.Clone(modernKEX),
				"ecdh-sha2-nistp256", "ecdh-sha2-nistp384", "ecdh-sha2-nistp521",
				"diffie-hellman-group16-sha512", "diffie-hellman-group14-sha256"),
			ciphers: ciphers,
			macs:    append(slices.Clone(modernMACs), "hmac-sha2-256", "hmac-sha2-512"),
		},
	}
	for _, name := range append(slices.Clone(CryptoPolicies), "") {
		p, err := policy(name)
		if err != nil {
			t.Fatal(err)
		}
		w, ok := want[name]
		if name == "" {
			w, ok = want[PolicyModern], true // the default
		}
		if !ok {
			t.Fatalf("policy %q is not in ROADMAP §7.6", name)
		}
		for _, l := range []struct {
			kind      string
			got, want []string
		}{{"kex", p.kex, w.kex}, {"ciphers", p.ciphers, w.ciphers}, {"macs", p.macs, w.macs}} {
			if !slices.Equal(l.got, l.want) {
				t.Errorf("policy %q %s = %q, ROADMAP §7.6 says %q", name, l.kind, l.got, l.want)
			}
		}
	}
}
