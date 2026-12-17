// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"container/list"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// Ban defaults (ROADMAP §7.5).
const (
	DefaultBanAfterFailures = 10
	DefaultBanWithin        = 10 * time.Minute
	DefaultBanDuration      = 30 * time.Minute
	DefaultMaxBanEntries    = 65536
)

// SourceAddr returns the IP address of a connection's remote address,
// unmapped and without zone. ok is false for non-IP addresses.
func SourceAddr(addr net.Addr) (netip.Addr, bool) {
	if addr == nil {
		return netip.Addr{}, false
	}
	var ip netip.Addr
	if a, ok := addr.(*net.TCPAddr); ok {
		ip, _ = netip.AddrFromSlice(a.IP)
	} else if ap, err := netip.ParseAddrPort(addr.String()); err == nil {
		ip = ap.Addr()
	}
	if !ip.IsValid() {
		return netip.Addr{}, false
	}
	return ip.Unmap().WithZone(""), true
}

// SourceKey returns the key that connection limits and bans count by: the
// IPv4 address, or the /64 network of an IPv6 address, since one IPv6 host
// usually controls a whole /64.
func SourceKey(ip netip.Addr) netip.Prefix {
	if ip.Is4() {
		return netip.PrefixFrom(ip, 32)
	}
	p, _ := ip.Prefix(64)
	return p
}

// wideBits is the network of an IPv6 source that bans count as well: a
// /48 is commonly given to one customer, who can use any of its 65 536
// /64s. It is banned after wideFactor times AfterFailures within Within,
// so one source alone does not ban it, and a client changing its /64 is
// banned all the same. IPv4 addresses have no such network.
const (
	wideBits   = 48
	wideFactor = 4
)

// wideKey returns the /48 of an IPv6 address; ok is false for IPv4.
func wideKey(ip netip.Addr) (netip.Prefix, bool) {
	if ip.Is4() {
		return netip.Prefix{}, false
	}
	p, _ := ip.Prefix(wideBits)
	return p, true
}

// BanOptions configures a BanTable.
type BanOptions struct {
	AfterFailures int            // failures of a source that start a ban...
	Within        time.Duration  // ...when they happen within this window
	Duration      time.Duration  // length of a ban
	Exempt        []netip.Prefix // never banned
	MaxEntries    int            // per table (failures and bans); default DefaultMaxBanEntries
}

// BanTable bans sources that keep failing authentication. The caller
// decides what a failure is (the server counts each wrong password,
// rejected keys once per connection, so that an agent with many keys does
// not ban its owner, and a connection that reaches the handshake timeout
// before login). Failures of an IPv6 source count for its /48 too (see
// wideBits). Both tables are bounded LRUs: a flood of sources evicts the
// oldest entries instead of growing memory.
type BanTable struct {
	opts  BanOptions
	now   func() time.Time
	start time.Time

	mu       sync.Mutex
	failures *lru[netip.Prefix, []time.Duration] // recent failure times since start, oldest first
	bans     *lru[netip.Prefix, time.Duration]   // end of the ban since start
}

// NewBanTable returns a BanTable; zero options take the defaults.
func NewBanTable(o BanOptions) *BanTable {
	o = o.withDefaults()
	b := &BanTable{opts: o, now: time.Now}
	b.start = b.now()
	b.failures = newLRU[netip.Prefix, []time.Duration](o.MaxEntries)
	b.bans = newLRU[netip.Prefix, time.Duration](o.MaxEntries)
	return b
}

func (o BanOptions) withDefaults() BanOptions {
	if o.AfterFailures <= 0 {
		o.AfterFailures = DefaultBanAfterFailures
	}
	if o.Within <= 0 {
		o.Within = DefaultBanWithin
	}
	if o.Duration <= 0 {
		o.Duration = DefaultBanDuration
	}
	if o.MaxEntries <= 0 {
		o.MaxEntries = DefaultMaxBanEntries
	}
	o.Exempt = slices.Clone(o.Exempt)
	return o
}

// SetOptions changes the options of a running table (configuration
// reload); zero options take the defaults. Recorded failures and bans
// stay: a ban keeps the end it got, and a source newly exempt is let in
// at once. A smaller MaxEntries evicts the oldest entries.
func (b *BanTable) SetOptions(o BanOptions) {
	o = o.withDefaults()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.opts = o
	b.failures.resize(o.MaxEntries)
	b.bans.resize(o.MaxEntries)
}

// Options returns the options, with the defaults applied.
func (b *BanTable) Options() BanOptions {
	b.mu.Lock()
	defer b.mu.Unlock()
	o := b.opts
	o.Exempt = slices.Clone(o.Exempt)
	return o
}

// exempt reports whether ip is never banned; b.mu must be held.
func (b *BanTable) exempt(ip netip.Addr) bool {
	for _, p := range b.opts.Exempt {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (b *BanTable) elapsed() time.Duration { return b.now().Sub(b.start) }

// Banned reports whether ip is banned now: its source (SourceKey), or the
// /48 of an IPv6 source.
func (b *BanTable) Banned(ip netip.Addr) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.exempt(ip) {
		return false
	}
	now := b.elapsed()
	wide, ok := wideKey(ip)
	return b.banned(SourceKey(ip), now) || ok && b.banned(wide, now)
}

// banned reports whether the ban of key lasts at now, and forgets an
// expired one; b.mu must be held.
func (b *BanTable) banned(key netip.Prefix, now time.Duration) bool {
	until, ok := b.bans.get(key)
	if !ok {
		return false
	}
	if now >= until {
		b.bans.remove(key)
		return false
	}
	return true
}

// Fail records a failure of ip and returns what it banned: ip's source
// (SourceKey) or, for IPv6, its /48; ok is false when it banned nothing.
// Failures of a source that is banned already are not recorded, so one
// burst starts one ban.
func (b *BanTable) Fail(ip netip.Addr) (banned netip.Prefix, ok bool) {
	src := SourceKey(ip)
	wide, hasWide := wideKey(ip)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.exempt(ip) {
		return netip.Prefix{}, false
	}
	now := b.elapsed()
	if b.banned(src, now) || hasWide && b.banned(wide, now) {
		return netip.Prefix{}, false
	}
	srcBanned := b.record(src, now, b.opts.AfterFailures)
	if hasWide && b.record(wide, now, wideFactor*b.opts.AfterFailures) {
		return wide, true
	}
	if srcBanned {
		return src, true
	}
	return netip.Prefix{}, false
}

// record counts a failure of key at now and bans key once it has after
// failures within the window; b.mu must be held.
func (b *BanTable) record(key netip.Prefix, now time.Duration, after int) bool {
	times, _ := b.failures.get(key)
	keep := 0
	for keep < len(times) && now-times[keep] >= b.opts.Within {
		keep++
	}
	times = append(times[keep:], now)
	if len(times) < after {
		b.failures.put(key, times)
		return false
	}
	b.failures.remove(key)
	b.bans.put(key, now+b.opts.Duration)
	return true
}

// Duration returns the length of a ban.
func (b *BanTable) Duration() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.opts.Duration
}

// Len returns the number of tracked sources and of bans.
func (b *BanTable) Len() (failures, bans int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failures.len(), b.bans.len()
}

// Active returns the number of sources banned now. Expired bans are
// removed; a ban of a source that is now exempt as a whole is not
// counted.
func (b *BanTable) Active() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.elapsed()
	n := 0
	for e := b.bans.ll.Back(); e != nil; {
		prev := e.Prev()
		en := e.Value.(*lruEntry[netip.Prefix, time.Duration])
		switch {
		case now >= en.v:
			b.bans.remove(en.k)
		case !b.exemptPrefix(en.k):
			n++
		}
		e = prev
	}
	return n
}

// exemptPrefix reports whether every address of src is exempt; b.mu must
// be held.
func (b *BanTable) exemptPrefix(src netip.Prefix) bool {
	for _, p := range b.opts.Exempt {
		if p.Bits() <= src.Bits() && p.Contains(src.Addr()) {
			return true
		}
	}
	return false
}

// lru is a map bounded to max entries that evicts the least recently used.
type lru[K comparable, V any] struct {
	max int
	ll  *list.List
	m   map[K]*list.Element
}

type lruEntry[K comparable, V any] struct {
	k K
	v V
}

func newLRU[K comparable, V any](limit int) *lru[K, V] {
	return &lru[K, V]{max: limit, ll: list.New(), m: make(map[K]*list.Element)}
}

func (l *lru[K, V]) get(k K) (V, bool) {
	if e, ok := l.m[k]; ok {
		l.ll.MoveToFront(e)
		return e.Value.(*lruEntry[K, V]).v, true
	}
	var zero V
	return zero, false
}

func (l *lru[K, V]) put(k K, v V) {
	if e, ok := l.m[k]; ok {
		e.Value.(*lruEntry[K, V]).v = v
		l.ll.MoveToFront(e)
		return
	}
	l.m[k] = l.ll.PushFront(&lruEntry[K, V]{k, v})
	l.evict()
}

// resize changes the bound, evicting the least recently used entries.
func (l *lru[K, V]) resize(limit int) {
	l.max = limit
	l.evict()
}

func (l *lru[K, V]) evict() {
	for l.ll.Len() > l.max {
		oldest := l.ll.Back()
		l.ll.Remove(oldest)
		delete(l.m, oldest.Value.(*lruEntry[K, V]).k)
	}
}

func (l *lru[K, V]) remove(k K) {
	if e, ok := l.m[k]; ok {
		l.ll.Remove(e)
		delete(l.m, k)
	}
}

func (l *lru[K, V]) len() int { return l.ll.Len() }
