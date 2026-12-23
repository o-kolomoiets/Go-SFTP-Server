// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func newKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func authorizedLine(t *testing.T, options string, k ssh.PublicKey) string {
	t.Helper()
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
	if options != "" {
		line = options + " " + line
	}
	return line + " test@example"
}

func TestParseAuthorizedKeys(t *testing.T) {
	t.Parallel()

	k := newKey(t)
	smallRSA, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	weak, err := ssh.NewPublicKey(&smallRSA.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		line    string
		ok      bool
		warning string
	}{
		{"plain", authorizedLine(t, "", k), true, ""},
		{"restrictions are ignored", authorizedLine(t, "restrict,no-pty,no-port-forwarding", k), true, ""},
		{"from CIDR", authorizedLine(t, `from="10.0.0.0/8,192.0.2.7"`, k), true, ""},
		{"from hostname", authorizedLine(t, `from="*.example.org"`, k), false, "only IP addresses"},
		{"expiry", authorizedLine(t, `expiry-time="20990101"`, k), true, ""},
		{"bad expiry", authorizedLine(t, `expiry-time="tomorrow"`, k), false, "expiry-time"},
		{"command is rejected", authorizedLine(t, `command="/bin/sh"`, k), false, "command= is supported only as internal-sftp"},
		{"command internal-sftp", authorizedLine(t, `command="internal-sftp"`, k), true, ""},
		{"cert-authority", authorizedLine(t, "cert-authority", k), true, ""},
		{"permitopen is rejected", authorizedLine(t, `permitopen="localhost:80"`, k), false, "unsupported option"},
		{"verify-required", authorizedLine(t, "verify-required", k), false, "verify-required"},
		{"weak RSA", authorizedLine(t, "", weak), false, "1024 bits"},
		{"garbage", "ssh-ed25519 not-base64", false, "cannot parse"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			keys, warnings := ParseAuthorizedKeys([]byte("# comment\n\n"+tt.line+"\n"), "keys")
			if got := len(keys) == 1; got != tt.ok {
				t.Fatalf("accepted = %v, want %v (warnings %q)", got, tt.ok, warnings)
			}
			if tt.ok {
				if keys[0].Source != "keys:3" {
					t.Errorf("Source = %q, want keys:3", keys[0].Source)
				}
				return
			}
			if len(warnings) != 1 || !strings.HasPrefix(warnings[0], "keys:3: ") || !strings.Contains(warnings[0], tt.warning) {
				t.Errorf("warnings = %q, want one for keys:3 containing %q", warnings, tt.warning)
			}
		})
	}
}

// A key in another format gets one warning, which says what to do and holds
// nothing of the key; the lines around it count as before.
func TestParseAuthorizedKeysOtherFormats(t *testing.T) {
	t.Parallel()

	good := authorizedLine(t, "", newKey(t))
	const secret = "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW"
	private := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + secret + "\nQyNTUxOQAAACBSzZ+nOrrk2WwG\n-----END OPENSSH PRIVATE KEY-----"
	const putty = "PuTTY-User-Key-File-3: ssh-ed25519\nEncryption: none\nComment: \nPublic-Lines: 1\nAAAAC3Nz\nPrivate-Lines: 1\nAAAA"
	refused := `command="/bin/sh" ` + good
	for _, tt := range []struct {
		name, data string
		keys       int
		warnings   []string // where and a part of each
	}{
		{"OpenSSH private key", private, 0, []string{"keys:1: ", "private key"}},
		{"on one line, as pasted into a field", strings.ReplaceAll(private, "\n", " "), 0, []string{"keys:1: ", "private key"}},
		{"without its first line", secret, 0, []string{"keys:1: ", "private key"}},
		{"PEM private key", "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\n\nMIIE\n-----END RSA PRIVATE KEY-----", 0, []string{"keys:1: ", "private key"}},
		{"PuTTY private key", putty + "\nPrivate-MAC: 00", 0, []string{"keys:1: ", "private key"}},
		{"SSH2 public key", "---- BEGIN SSH2 PUBLIC KEY ----\nComment: \"x\"\nAAAAC3Nz\n---- END SSH2 PUBLIC KEY ----", 0, []string{"keys:1: ", "ssh-keygen -i -f"}},
		{"between good lines", good + "\n" + private + "\n" + good, 2, []string{"keys:2: ", "private key"}},
		{"a wrong line after it", private + "\nnonsense", 0, []string{"keys:1: ", "private key", "keys:5: ", "cannot parse key"}},
		{"a wrong line after a PuTTY key", putty + "\nPrivate-MAC: 00\nnonsense", 0, []string{"keys:1: ", "private key", "keys:9: ", "cannot parse key"}},
		{"a refused line after a part of one", putty + "\n" + refused, 0, []string{"keys:1: ", "private key", "keys:8: ", "command="}},
		{"a broken key after a part of one", secret + "\nssh-ed25519 AAAA alice", 0, []string{"keys:1: ", "private key", "keys:2: ", "cannot parse key"}},
		{"a good and a wrong line after a part of one", secret + "\n" + good + "\nnonsense", 1, []string{"keys:1: ", "private key", "keys:3: ", "cannot parse key"}},
		{"two in a row", secret + "\n" + putty + "\nPrivate-MAC: 00\n" + private, 0, []string{"keys:1: ", "private key", "keys:2: ", "private key", "keys:10: ", "private key"}},
		{"a comment that names one", good + " MY PRIVATE KEY-----", 1, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			keys, warnings := ParseAuthorizedKeys([]byte(tt.data), "keys")
			if len(keys) != tt.keys || len(warnings) != len(tt.warnings)/2 {
				t.Fatalf("%d keys, warnings %q; want %d and %d", len(keys), warnings, tt.keys, len(tt.warnings)/2)
			}
			for i, w := range warnings {
				if !strings.HasPrefix(w, tt.warnings[2*i]) || !strings.Contains(w, tt.warnings[2*i+1]) {
					t.Errorf("warning %q, want %q", w, tt.warnings[2*i:2*i+2])
				}
				if strings.Contains(w, secret[:20]) {
					t.Errorf("warning %q holds the key", w)
				}
			}
		})
	}
}

type fakeConn struct {
	ssh.ConnMetadata
	user string
	addr net.Addr
}

func (c fakeConn) User() string { return c.user }
func (c fakeConn) RemoteAddr() net.Addr {
	if c.addr != nil {
		return c.addr
	}
	return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1}
}
func (c fakeConn) SessionID() []byte     { return nil }
func (c fakeConn) ClientVersion() []byte { return nil }

func TestPublicKey(t *testing.T) {
	t.Parallel()

	good, other := newKey(t), newKey(t)
	keys, _ := ParseAuthorizedKeys([]byte(authorizedLine(t, `from="10.0.0.0/8"`, good)), "keys")
	a := New("", keys)

	perms, err := a.PublicKey(fakeConn{user: "alice"}, good)
	if err != nil {
		t.Fatalf("PublicKey(good) error = %v", err)
	}
	if u, ok := UserFrom(perms); !ok || u != "alice" {
		t.Errorf("UserFrom() = %q, %v", u, ok)
	}
	if perms.CriticalOptions["source-address"] != "10.0.0.0/8" {
		t.Errorf("source-address = %q", perms.CriticalOptions["source-address"])
	}
	if perms.Extensions[ExtFingerprint] != ssh.FingerprintSHA256(good) {
		t.Errorf("fingerprint extension = %q", perms.Extensions[ExtFingerprint])
	}

	if _, err := a.PublicKey(fakeConn{user: "alice"}, other); err == nil {
		t.Error("unknown key accepted")
	}
	if _, err := a.PublicKey(fakeConn{user: "bad\x00name"}, good); err == nil {
		t.Error("control characters in the user name accepted")
	}

	restricted := New("alice", keys)
	if _, err := restricted.PublicKey(fakeConn{user: "bob"}, good); err == nil {
		t.Error("--user restriction ignored")
	}
}

func TestPublicKeyExpired(t *testing.T) {
	t.Parallel()

	k := newKey(t)
	keys, _ := ParseAuthorizedKeys([]byte(authorizedLine(t, `expiry-time="20300101Z"`, k)), "keys")
	a := New("", keys)
	a.now = func() time.Time { return time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC) }
	if _, err := a.PublicKey(fakeConn{user: "alice"}, k); err == nil {
		t.Error("expired key accepted")
	}
	a.now = func() time.Time { return time.Date(2029, 12, 31, 0, 0, 0, 0, time.UTC) }
	if _, err := a.PublicKey(fakeConn{user: "alice"}, k); err != nil {
		t.Errorf("key before expiry rejected: %v", err)
	}
}

func mustPrefixes(t *testing.T, ss ...string) []netip.Prefix {
	t.Helper()
	ps := make([]netip.Prefix, 0, len(ss))
	for _, s := range ss {
		p, err := ParsePrefix(s)
		if err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	return ps
}

func TestUsers(t *testing.T) {
	t.Parallel()

	aliceKey, bobKey, carolKey, daveKey := newKey(t), newKey(t), newKey(t), newKey(t)
	key := func(k ssh.PublicKey) []Key { return []Key{{Key: k}} }
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	a := NewUsers([]User{
		{Name: "alice", Keys: key(aliceKey)},
		{Name: "bob", Keys: key(bobKey), AllowFrom: mustPrefixes(t, "10.0.0.0/8", "2001:db8::/32")},
		{Name: "carol", Keys: key(carolKey), Expires: now.Add(-time.Minute)},
		{Name: "dave", Keys: key(daveKey), Disabled: true},
	})
	a.now = func() time.Time { return now }
	if a.Len() != 4 {
		t.Errorf("Len() = %d", a.Len())
	}

	tcp := func(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 5000} }
	for _, tt := range []struct {
		name string
		user string
		key  ssh.PublicKey
		addr net.Addr
		ok   bool
	}{
		{"own key", "alice", aliceKey, nil, true},
		{"another user's key", "alice", bobKey, nil, false},
		{"unknown user", "mallory", aliceKey, nil, false},
		{"zero-config names are not users", "Alice", aliceKey, nil, false},
		{"allowed IPv4", "bob", bobKey, tcp("10.1.2.3"), true},
		{"allowed IPv4-mapped", "bob", bobKey, tcp("::ffff:10.1.2.3"), true},
		{"allowed IPv6", "bob", bobKey, tcp("2001:db8::7"), true},
		{"disallowed address", "bob", bobKey, tcp("192.0.2.1"), false},
		{"expired", "carol", carolKey, nil, false},
		{"disabled", "dave", daveKey, nil, false},
	} {
		_, err := a.PublicKey(fakeConn{user: tt.user, addr: tt.addr}, tt.key)
		if (err == nil) != tt.ok {
			t.Errorf("%s: err = %v, want ok = %v", tt.name, err, tt.ok)
		}
	}
}

// Recheck repeats the decision of a login against a reloaded configuration
// without verifying the password again.
func TestRecheck(t *testing.T) {
	t.Parallel()

	aliceKey, otherKey := newKey(t), newKey(t)
	hash := func(pw string) PasswordHash {
		t.Helper()
		s, err := HashPassword([]byte(pw))
		if err != nil {
			t.Fatal(err)
		}
		h, err := ParsePasswordHash(s)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	pw, changed := hash("secret"), hash("changed")
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	conn := fakeConn{user: "alice", addr: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 5000}}
	alice := User{Name: "alice", Keys: []Key{{Key: aliceKey}}, Password: pw}
	before := NewUsers([]User{alice})
	keyPerms, err := before.PublicKey(conn, aliceKey)
	if err != nil {
		t.Fatal(err)
	}
	pwPerms, _, err := before.CheckPassword(conn, []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	restricted, _ := ParseAuthorizedKeys([]byte(authorizedLine(t, `from="10.0.0.0/8"`, aliceKey)), "test")

	with := func(change func(u *User)) []User {
		u := alice
		change(&u)
		return []User{u}
	}
	for _, tt := range []struct {
		name    string
		a       *Authenticator
		key, pw bool
	}{
		{"unchanged", NewUsers([]User{alice}), true, true},
		{"user removed", NewUsers(nil), false, false},
		{"disabled", NewUsers(with(func(u *User) { u.Disabled = true })), false, false},
		{"expired", NewUsers(with(func(u *User) { u.Expires = now.Add(-time.Minute) })), false, false},
		{"address no longer allowed", NewUsers(with(func(u *User) { u.AllowFrom = mustPrefixes(t, "192.0.2.0/24") })), false, false},
		{"key removed", NewUsers(with(func(u *User) { u.Keys = []Key{{Key: otherKey}} })), false, true},
		{"key options changed", NewUsers(with(func(u *User) { u.Keys = restricted })), false, true},
		{"password changed", NewUsers(with(func(u *User) { u.Password = changed })), true, false},
		{"password removed", NewUsers(with(func(u *User) { u.Password = nil })), true, false},
		{"zero-config with the key", New("", []Key{{Key: aliceKey}}), true, false},
		{"zero-config without the key", New("", []Key{{Key: otherKey}}), false, false},
	} {
		tt.a.now = func() time.Time { return now }
		if got := tt.a.Recheck(conn, keyPerms); got != tt.key {
			t.Errorf("%s: public key login rechecked %v", tt.name, got)
		}
		if got := tt.a.Recheck(conn, pwPerms); got != tt.pw {
			t.Errorf("%s: password login rechecked %v", tt.name, got)
		}
	}
	if before.Recheck(conn, nil) || before.Recheck(conn, newPermissions("alice", "keyboard-interactive")) {
		t.Error("Recheck accepted permissions without a login")
	}
}

// KnownKey refuses a user's key like any other failure when the account or
// the key may not log in, with the reason; VerifiedKey checks again after
// the signature, against the configuration current then.
func TestKeyRefusalReasons(t *testing.T) {
	t.Parallel()

	k := newKey(t)
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	expiring, _ := ParseAuthorizedKeys([]byte(authorizedLine(t, `expiry-time="20261001"`, k)), "test")
	fenced, _ := ParseAuthorizedKeys([]byte(authorizedLine(t, `from="10.0.0.0/8"`, k)), "test")
	conn := fakeConn{user: "alice", addr: &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 1}}
	reasonOf := func(err error) string {
		if re, ok := errors.AsType[*RefusedError](err); ok {
			return re.Reason
		}
		return ""
	}
	users := func(u User) *Authenticator {
		u.Name = "alice"
		a := NewUsers([]User{u})
		a.now = func() time.Time { return now }
		return a
	}
	for _, tt := range []struct {
		name   string
		user   User
		reason string
	}{
		{"active", User{Keys: []Key{{Key: k}}}, ""},
		{"disabled", User{Keys: []Key{{Key: k}}, Disabled: true}, ReasonDisabled},
		{"expired", User{Keys: []Key{{Key: k}}, Expires: now.Add(-time.Hour)}, ReasonExpired},
		{"address", User{Keys: []Key{{Key: k}}, AllowFrom: mustPrefixes(t, "10.0.0.0/8")}, ReasonAddress},
		{"key expired", User{Keys: expiring}, ReasonKeyExpired},
	} {
		a := users(tt.user)
		_, err := a.KnownKey(conn, k)
		if (err == nil) != (tt.reason == "") || reasonOf(err) != tt.reason {
			t.Errorf("%s: KnownKey = %v, want reason %q", tt.name, err, tt.reason)
		}
		if _, err := a.PublicKey(conn, k); (err == nil) != (tt.reason == "") || reasonOf(err) != "" {
			t.Errorf("%s: PublicKey = %v", tt.name, err)
		}
	}

	a := users(User{Keys: []Key{{Key: k}}})
	if _, err := a.KnownKey(conn, newKey(t)); err == nil || reasonOf(err) != "" {
		t.Errorf("KnownKey with another key = %v; want a failure without a reason", err)
	}
	if _, err := NewUsers(nil).KnownKey(conn, k); err == nil || reasonOf(err) != "" {
		t.Errorf("KnownKey of an unknown user = %v; want a failure without a reason", err)
	}
	perms, err := a.KnownKey(conn, k)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.VerifiedKey(conn, k, perms); err != nil {
		t.Errorf("VerifiedKey without a reload: %v", err)
	}
	// A reload between the query and the signature.
	for _, tt := range []struct {
		name   string
		a      *Authenticator
		reason string
	}{
		{"user removed", NewUsers(nil), ReasonRemoved},
		{"key removed", users(User{Keys: []Key{{Key: newKey(t)}}}), ReasonRemoved},
		{"key restricted", users(User{Keys: fenced}), ReasonRemoved},
		{"disabled", users(User{Keys: []Key{{Key: k}}, Disabled: true}), ReasonDisabled},
	} {
		if _, err := tt.a.VerifiedKey(conn, k, perms); reasonOf(err) != tt.reason {
			t.Errorf("%s: VerifiedKey = %v, want reason %s", tt.name, err, tt.reason)
		}
	}
}

// TestPublicKeyAuthAlgorithms: server-sig-algs lists only algorithms for
// key types gosftpd accepts, whatever x/crypto adds (ML-DSA with Go 1.27).
func TestPublicKeyAuthAlgorithms(t *testing.T) {
	t.Parallel()
	accepted := []string{
		ssh.KeyAlgoED25519, ssh.KeyAlgoSKED25519, ssh.KeyAlgoSKECDSA256,
		ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512,
	}
	in := append(slices.Clone(accepted), ssh.KeyAlgoRSA, "ssh-dss", "ssh-mldsa-44", "ssh-mldsa-65", "ssh-mldsa-87")
	if got := acceptedAuthAlgorithms(in); !slices.Equal(got, accepted) {
		t.Errorf("acceptedAuthAlgorithms = %v, want %v", got, accepted)
	}
	got := PublicKeyAuthAlgorithms()
	for _, a := range got {
		if !slices.Contains(accepted, a) {
			t.Errorf("PublicKeyAuthAlgorithms offers %s, whose keys are refused", a)
		}
	}
	for _, a := range []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512} {
		if !slices.Contains(got, a) {
			t.Errorf("PublicKeyAuthAlgorithms = %v, want %s in it", got, a)
		}
	}
}

func TestParsePrefix(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"10.0.0.0/8":           "10.0.0.0/8",
		"10.1.2.3/8":           "10.0.0.0/8",
		"192.0.2.7":            "192.0.2.7/32",
		"2001:db8::1":          "2001:db8::1/128",
		"::ffff:192.0.2.0/120": "192.0.2.0/24",
	} {
		p, err := ParsePrefix(in)
		if err != nil || p.String() != want {
			t.Errorf("ParsePrefix(%q) = %v, %v; want %s", in, p, err, want)
		}
	}
	if p, err := ParsePrefix("\t127.0.0.1\n"); err != nil || p.String() != "127.0.0.1/32" {
		t.Errorf("surrounding space: %v, %v", p, err)
	}
	for _, in := range []string{"", "example.org", "10.0.0.0/33", "fe80::1%eth0"} {
		if _, err := ParsePrefix(in); err == nil {
			t.Errorf("ParsePrefix(%q) succeeded", in)
		}
	}
}

func TestValidUserName(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"alice": true, "partner-acme": true, "a.b_c": true, "0": true,
		"": false, "Alice": false, "-x": false, ".x": false, "a b": false, strings.Repeat("a", 33): false,
	} {
		if got := ValidUserName(name); got != want {
			t.Errorf("ValidUserName(%q) = %v", name, got)
		}
	}
}
