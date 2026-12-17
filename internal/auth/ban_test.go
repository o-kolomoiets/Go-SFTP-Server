// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestSource(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		addr net.Addr
		ip   string
		key  string
	}{
		{&net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 1}, "192.0.2.7", "192.0.2.7/32"},
		{&net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.7"), Port: 1}, "192.0.2.7", "192.0.2.7/32"},
		{&net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:3:4:5:6"), Port: 1, Zone: "eth0"}, "2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{&net.UDPAddr{IP: net.ParseIP("10.0.0.1"), Port: 1}, "10.0.0.1", "10.0.0.1/32"},
	} {
		ip, ok := SourceAddr(tt.addr)
		if !ok || ip.String() != tt.ip {
			t.Errorf("SourceAddr(%v) = %v, %v; want %s", tt.addr, ip, ok, tt.ip)
			continue
		}
		if got := SourceKey(ip).String(); got != tt.key {
			t.Errorf("SourceKey(%v) = %s, want %s", ip, got, tt.key)
		}
	}
	if _, ok := SourceAddr(&net.UnixAddr{Name: "pipe"}); ok {
		t.Error("SourceAddr accepted a Unix address")
	}
	if _, ok := SourceAddr(nil); ok {
		t.Error("SourceAddr accepted nil")
	}
}

// fails reports whether Fail banned something.
func fails(b *BanTable, ip netip.Addr) bool {
	_, ok := b.Fail(ip)
	return ok
}

func newTestBans(o BanOptions) (*BanTable, *time.Time) {
	b := NewBanTable(o)
	now := b.start
	b.now = func() time.Time { return now }
	return b, &now
}

func TestBanTable(t *testing.T) {
	t.Parallel()

	b, now := newTestBans(BanOptions{
		AfterFailures: 3,
		Within:        10 * time.Minute,
		Duration:      30 * time.Minute,
		Exempt:        mustPrefixes(t, "127.0.0.0/8", "::1/128"),
	})
	ip := netip.MustParseAddr("203.0.113.5")

	for range 2 {
		if fails(b, ip) {
			t.Fatal("banned before the limit")
		}
	}
	if b.Banned(ip) {
		t.Fatal("Banned before the limit")
	}
	*now = now.Add(11 * time.Minute) // the first two failures leave the window
	for range 2 {
		if fails(b, ip) {
			t.Fatal("old failures still counted")
		}
	}
	*now = now.Add(time.Minute)
	if !fails(b, ip) {
		t.Fatal("third failure within the window did not ban")
	}
	if !b.Banned(ip) {
		t.Fatal("not banned after the limit")
	}
	if b.Banned(netip.MustParseAddr("203.0.113.6")) {
		t.Error("ban spread to a neighbouring IPv4 address")
	}
	*now = now.Add(30 * time.Minute)
	if b.Banned(ip) {
		t.Error("ban outlived its duration")
	}
	if f, n := b.Len(); f != 0 || n != 0 {
		t.Errorf("Len() = %d, %d after the ban expired", f, n)
	}

	// IPv6 sources are banned per /64.
	v6 := netip.MustParseAddr("2001:db8:0:1::10")
	for range 3 {
		b.Fail(v6)
	}
	if !b.Banned(netip.MustParseAddr("2001:db8:0:1::99")) {
		t.Error("IPv6 ban does not cover the /64")
	}
	if b.Banned(netip.MustParseAddr("2001:db8:0:2::10")) {
		t.Error("IPv6 ban covers another /64")
	}

	// Exempt sources are never banned.
	for _, s := range []string{"127.0.0.1", "::1"} {
		lo := netip.MustParseAddr(s)
		for range 10 {
			if fails(b, lo) {
				t.Errorf("%s banned although exempt", s)
			}
		}
		if b.Banned(lo) {
			t.Errorf("%s banned although exempt", s)
		}
	}
	// An exempt address stays exempt when its /64 is banned.
	for range 3 {
		b.Fail(netip.MustParseAddr("::2"))
	}
	if !b.Banned(netip.MustParseAddr("::2")) {
		t.Fatal("::/64 not banned")
	}
	if b.Banned(netip.MustParseAddr("::1")) {
		t.Error("exempt ::1 banned with its /64")
	}
}

func TestBanTableBounded(t *testing.T) {
	t.Parallel()

	b, _ := newTestBans(BanOptions{AfterFailures: 2, MaxEntries: 1000})
	var buf [16]byte
	buf[0], buf[1] = 0x20, 0x01
	for i := range 1_000_000 {
		binary.BigEndian.PutUint32(buf[2:6], uint32(i)) // a /48 each
		b.Fail(netip.AddrFrom16(buf))
	}
	for i := range 100_000 { // and bans
		binary.BigEndian.PutUint32(buf[2:6], uint32(2_000_000+i))
		b.Fail(netip.AddrFrom16(buf))
		b.Fail(netip.AddrFrom16(buf))
	}
	if f, n := b.Len(); f > 1000 || n != 1000 {
		t.Errorf("Len() = %d, %d; want at most 1000 and exactly 1000", f, n)
	}
	for i := range 100_000 { // time held, a /48 each
		binary.BigEndian.PutUint32(buf[2:6], uint32(3_000_000+i))
		b.Hold(netip.AddrFrom16(buf), time.Second, time.Minute)
	}
	if n, w, wh := b.held.len(), b.wide.len(), b.wideHeld.len(); n > 1000 || w > wideEntries(1000) || wh > wideEntries(1000) {
		t.Errorf("held %d, /48 failures %d, /48 held %d; want at most 1000, %d, %d", n, w, wh, wideEntries(1000), wideEntries(1000))
	}

	// Two failures in a row from the same source still ban it.
	ip := netip.MustParseAddr("198.51.100.1")
	b.Fail(ip)
	if !fails(b, ip) || !b.Banned(ip) {
		t.Error("a full table stopped banning")
	}
}

// A reload changes the options of the running table: bans stay, a newly
// exempt source is let in, a smaller table evicts the oldest entries.
func TestBanTableSetOptions(t *testing.T) {
	t.Parallel()

	b, now := newTestBans(BanOptions{AfterFailures: 2, Duration: time.Hour})
	ip := netip.MustParseAddr("203.0.113.5")
	other := netip.MustParseAddr("198.51.100.9")
	b.Fail(ip)
	if !fails(b, ip) {
		t.Fatal("not banned")
	}
	b.Fail(other)

	b.SetOptions(BanOptions{AfterFailures: 1, Duration: time.Minute})
	if !b.Banned(ip) {
		t.Error("a reload lifted a ban")
	}
	if b.Duration() != time.Minute {
		t.Errorf("Duration() = %v", b.Duration())
	}
	*now = now.Add(2 * time.Minute)
	if !b.Banned(ip) {
		t.Error("a ban lost the end it got")
	}
	if !fails(b, other) {
		t.Error("the new threshold does not apply")
	}

	b.SetOptions(BanOptions{Exempt: mustPrefixes(t, "203.0.113.0/24")})
	if b.Banned(ip) {
		t.Error("a newly exempt source is still banned")
	}

	b.SetOptions(BanOptions{AfterFailures: 5, MaxEntries: 1})
	if f, n := b.Len(); f > 1 || n > 1 {
		t.Errorf("Len() = %d, %d after shrinking to 1", f, n)
	}
}

// Active counts bans in force: not expired, not of a source exempt as a
// whole; a ban of a /64 with one exempt address still counts.
func TestBanTableActive(t *testing.T) {
	t.Parallel()

	b, now := newTestBans(BanOptions{AfterFailures: 1, Duration: time.Hour, Exempt: mustPrefixes(t, "::1/128")})
	if n := b.Active(); n != 0 {
		t.Fatalf("Active() = %d on an empty table", n)
	}
	b.Fail(netip.MustParseAddr("203.0.113.5"))
	*now = now.Add(30 * time.Minute)
	b.Fail(netip.MustParseAddr("198.51.100.9"))
	b.Fail(netip.MustParseAddr("::2")) // bans ::/64, which holds the exempt ::1
	if n := b.Active(); n != 3 {
		t.Errorf("Active() = %d, want 3", n)
	}
	b.SetOptions(BanOptions{AfterFailures: 1, Duration: time.Hour, Exempt: mustPrefixes(t, "198.51.100.0/24", "::1/128")})
	if n := b.Active(); n != 2 {
		t.Errorf("Active() = %d with one source exempt, want 2", n)
	}
	*now = now.Add(31 * time.Minute) // the first ban expires
	if n := b.Active(); n != 1 {
		t.Errorf("Active() = %d after a ban expired, want 1", n)
	}
	if _, bans := b.Len(); bans != 2 {
		t.Errorf("Active() left %d entries, want the expired one removed", bans)
	}
}

// Failures of IPv6 sources count for their /48 too, which is banned after
// four times as many: a client changing its /64 within the /48 is banned
// all the same, and one /64 alone does not ban its neighbours.
func TestBanTableWide(t *testing.T) {
	t.Parallel()

	b, now := newTestBans(BanOptions{AfterFailures: 3, Duration: time.Hour, Exempt: mustPrefixes(t, "2001:db8:1:ff::1/128")})
	in48 := func(i int) netip.Addr {
		return netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, 0, byte(i), 15: 1})
	}
	// One /64 banned: its /48 is not.
	for range 3 {
		b.Fail(in48(0))
	}
	if !b.Banned(in48(0)) || b.Banned(in48(1)) {
		t.Fatalf("one /64: Banned = %v, its neighbour %v", b.Banned(in48(0)), b.Banned(in48(1)))
	}
	// Twelve failures in the /48, a few per /64, ban the whole /48.
	for i := 1; i <= 9; i++ {
		got, ok := b.Fail(in48(i))
		if i < 9 && ok {
			t.Fatalf("banned %v after %d failures in the /48", got, 3+i)
		}
		if i == 9 && (!ok || got.String() != "2001:db8:1::/48") {
			t.Fatalf("the twelfth failure in the /48 banned %v, %v; want 2001:db8:1::/48", got, ok)
		}
	}
	if !b.Banned(in48(200)) {
		t.Error("a /64 the client has not used yet is not banned with its /48")
	}
	if b.Banned(netip.MustParseAddr("2001:db8:2::1")) {
		t.Error("the ban covers another /48")
	}
	if b.Banned(netip.MustParseAddr("2001:db8:1:ff::1")) {
		t.Error("an exempt address is banned with its /48")
	}
	if _, ok := b.Fail(in48(10)); ok {
		t.Error("a failure in a banned /48 started another ban")
	}
	*now = now.Add(time.Hour)
	if b.Banned(in48(200)) {
		t.Error("the /48 ban outlived its duration")
	}

	// IPv4 addresses are counted one by one.
	for i := range 20 {
		if _, ok := b.Fail(netip.AddrFrom4([4]byte{198, 51, 100, byte(i)})); ok {
			t.Fatalf("one failure each of 20 IPv4 addresses banned something (at %d)", i)
		}
	}
}

// TestBanTableWideNeedsFourSources: one /64, banned again and again when
// bans are shorter than the window, does not ban its /48; four do. A /48
// ban that a /64's own ban comes with is one ban.
func TestBanTableWideNeedsFourSources(t *testing.T) {
	t.Parallel()

	b, now := newTestBans(BanOptions{AfterFailures: 3, Within: time.Hour, Duration: 5 * time.Minute})
	in48 := func(i int) netip.Addr {
		return netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, 0, byte(i), 15: 1})
	}
	for round := range 5 {
		for range 2 {
			b.Fail(in48(0))
		}
		got, ok := b.Fail(in48(0))
		if !ok || got.Bits() != 64 {
			t.Fatalf("round %d: the third failure banned %v, %v; want the /64", round, got, ok)
		}
		*now = now.Add(5 * time.Minute)
	}
	if b.Banned(in48(1)) {
		t.Fatal("one /64 banned its /48")
	}
	// Two more /64s make three sources: still not; a fourth one bans it.
	for i := 1; i <= 2; i++ {
		if got, ok := b.Fail(in48(i)); ok {
			t.Fatalf("banned %v with %d sources", got, i+1)
		}
	}
	if got, ok := b.Fail(in48(3)); !ok || got.String() != "2001:db8:1::/48" {
		t.Fatalf("the fourth source banned %v, %v; want the /48", got, ok)
	}

	// When the failure that bans the /48 also bans its /64, that is one
	// ban.
	b, _ = newTestBans(BanOptions{AfterFailures: 3})
	for _, i := range []int{1, 2, 3, 4, 5, 1, 2, 3, 4, 5, 6} {
		if got, ok := b.Fail(in48(i)); ok {
			t.Fatalf("banned %v", got)
		}
	}
	got, ok := b.Fail(in48(1)) // the twelfth in the /48, the third of /64 1
	if !ok || got.String() != "2001:db8:1::/48" {
		t.Fatalf("the failure that bans /64 1 and the /48 returned %v, %v; want the /48", got, ok)
	}
	if n := b.Active(); n != 1 {
		t.Errorf("Active = %d after one ban", n)
	}
	if !b.Banned(in48(1)) || !b.Banned(in48(9)) {
		t.Error("the /48 is not banned")
	}
}

// TestBanTableWideBounded: a /48 whose failures come from fewer than four
// /64s, banned and let in again while the window is long, keeps no more
// failure times than it needs.
func TestBanTableWideBounded(t *testing.T) {
	t.Parallel()

	b, now := newTestBans(BanOptions{AfterFailures: 1, Within: 24 * time.Hour, Duration: time.Second})
	for i := range 3000 {
		*now = now.Add(time.Second)
		b.Fail(netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, 0, byte(i % 3), 15: 1}))
	}
	w, _ := b.wide.get(netip.MustParsePrefix("2001:db8:1::/48"))
	if w == nil || len(w.times) > wideFactor {
		t.Fatalf("the /48 keeps %v", w)
	}
}

// TestBanTableHold: the time a source held slots, summed over its
// connections, counts one failure per unit, at most one per connection;
// what is left is forgotten after a quiet window.
func TestBanTableHold(t *testing.T) {
	t.Parallel()

	const unit = 30 * time.Second
	b, now := newTestBans(BanOptions{AfterFailures: 3, Within: 10 * time.Minute})
	ip := netip.MustParseAddr("192.0.2.1")
	for range 100 { // health checks
		if _, ok := b.Hold(ip, 10*time.Millisecond, unit); ok {
			t.Fatal("health checks banned the source")
		}
	}
	b.Hold(ip, unit-time.Second, unit) // one unit with the health checks
	b.Hold(ip, 100*time.Hour, unit)    // a server delay: one unit, not more
	b.Hold(ip, unit/2, unit)
	if b.Banned(ip) {
		t.Fatal("banned after two and a half units")
	}
	got, ok := b.Hold(ip, unit/2, unit)
	if !ok || got.String() != "192.0.2.1/32" || !b.Banned(ip) {
		t.Fatalf("the third unit banned %v, %v", got, ok)
	}

	// What is left of a unit is forgotten after a quiet window.
	b1, now1 := newTestBans(BanOptions{AfterFailures: 1, Within: 10 * time.Minute})
	b1.Hold(ip, unit-time.Second, unit)
	*now1 = now1.Add(10 * time.Minute)
	if _, ok := b1.Hold(ip, unit-time.Second, unit); ok {
		t.Fatal("time held before a quiet window counted")
	}
	if _, ok := b1.Hold(ip, time.Second, unit); !ok {
		t.Fatal("a full unit after the window did not count")
	}

	// A reload that lowers the handshake timeout starts the sum anew: what
	// was left of a long unit does not make short ones of health checks.
	b3, _ := newTestBans(BanOptions{AfterFailures: 1})
	b3.Hold(ip, 9*time.Minute, 10*time.Minute)
	for range 10 {
		if _, ok := b3.Hold(ip, 10*time.Millisecond, unit); ok {
			t.Fatal("time held under a longer timeout counted in units of a shorter one")
		}
	}

	// An exempt address and nonsense durations count nothing.
	b2, _ := newTestBans(BanOptions{AfterFailures: 1, Exempt: mustPrefixes(t, "192.0.2.99/32")})
	if _, ok := b2.Hold(netip.MustParseAddr("192.0.2.99"), unit, unit); ok {
		t.Error("an exempt address was banned")
	}
	for _, d := range [][2]time.Duration{{-time.Hour, unit}, {time.Hour, 0}} {
		if _, ok := b2.Hold(ip, d[0], d[1]); ok {
			t.Errorf("Hold(%v, %v) banned", d[0], d[1])
		}
	}
	*now = now.Add(time.Hour)
	if b.Banned(ip) {
		t.Error("the ban outlived its duration")
	}
}

// TestBanTableHoldWide: time held counts for the /48 as well, so a client
// that moves to another /64 for each connection, never completing a unit
// in any, is banned all the same.
func TestBanTableHoldWide(t *testing.T) {
	t.Parallel()

	const unit = 10 * time.Second
	b, _ := newTestBans(BanOptions{AfterFailures: 1})
	in48 := func(i int) netip.Addr {
		return netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, byte(i >> 8), byte(i), 15: 1})
	}
	// Units complete at the 2nd, 3rd, 4th and 5th connection, each in
	// another /64: the fourth bans the /48.
	for i := 1; i <= 5; i++ {
		got, ok := b.Hold(in48(i), unit-unit/100, unit)
		if ok != (i == 5) || ok && got.String() != "2001:db8:1::/48" {
			t.Fatalf("connection %d banned %v, %v", i, got, ok)
		}
	}
	if !b.Banned(in48(300)) {
		t.Error("the /48 is not banned")
	}
}
