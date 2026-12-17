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
// /64s. It is banned after wideFactor times AfterFailures failures
// within Within from at least wideFactor of its /64s: a client moving
// to another /64 is banned all the same, while one /64 alone, however
// often it fails, bans only itself. IPv4 addresses have no such network.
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

// wideFailures are the recent failures of a /48: their times, oldest
// first, and the /64s that failed last, each with its latest failure.
type wideFailures struct {
	times []time.Duration
	srcs  [wideFactor]srcFailure
}

type srcFailure struct {
	src netip.Prefix // zero: unused
	at  time.Duration
}

// add records a failure of src at now, keeping at most limit times.
func (w *wideFailures) add(src netip.Prefix, now, within time.Duration, limit int) {
	keep := max(0, len(w.times)+1-limit)
	for keep < len(w.times) && now-w.times[keep] >= within {
		keep++
	}
	w.times = append(w.times[keep:], now)
	i := slices.IndexFunc(w.srcs[:], func(f srcFailure) bool { return f.src == src })
	if i < 0 { // an unused entry, or else the one that failed longest ago
		i = 0
		for j, f := range w.srcs {
			if !f.src.IsValid() {
				i = j
				break
			}
			if f.at < w.srcs[i].at {
				i = j
			}
		}
	}
	w.srcs[i] = srcFailure{src, now}
}

// distinct returns how many /64s failed within the window.
func (w *wideFailures) distinct(now, within time.Duration) int {
	n := 0
	for _, f := range w.srcs {
		if f.src.IsValid() && now-f.at < within {
			n++
		}
	}
	return n
}

// heldTime is the time a source's connections held slots before login
// without logging in, less the whole units already counted as failures.
type heldTime struct {
	sum  time.Duration
	at   time.Duration // when it last grew, since start
	unit time.Duration // of sum: a reload that changes it starts anew
}

// wideEntries returns the bound of the /48 tables: a /48 keeps up to
// wideFactor times as many failures as a source, and a client with many
// /48s is left to the firewall.
func wideEntries(maxEntries int) int { return max(1, maxEntries/16) }

// BanOptions configures a BanTable.
type BanOptions struct {
	AfterFailures int            // failures of a source that start a ban...
	Within        time.Duration  // ...when they happen within this window
	Duration      time.Duration  // length of a ban
	Exempt        []netip.Prefix // never banned
	MaxEntries    int            // per table (failures and bans); default DefaultMaxBanEntries
}

// BanTable bans sources that keep failing authentication. The caller
// decides what a failure is (the server counts each wrong password, and
// rejected keys once per connection, so that an agent with many keys does
// not ban its owner), and reports the time connections held a slot before
// login without logging in (Hold). Failures of an IPv6 source count for
// its /48 too (see wideBits). The tables are bounded LRUs: a flood of
// sources evicts the oldest entries instead of growing memory.
type BanTable struct {
	opts  BanOptions
	now   func() time.Time
	start time.Time

	mu       sync.Mutex
	failures *lru[netip.Prefix, []time.Duration] // recent failure times since start, oldest first
	wide     *lru[netip.Prefix, *wideFailures]   // the same for /48s
	held     *lru[netip.Prefix, heldTime]
	wideHeld *lru[netip.Prefix, heldTime]
	bans     *lru[netip.Prefix, time.Duration] // end of the ban since start
}

// NewBanTable returns a BanTable; zero options take the defaults.
func NewBanTable(o BanOptions) *BanTable {
	o = o.withDefaults()
	b := &BanTable{opts: o, now: time.Now}
	b.start = b.now()
	b.failures = newLRU[netip.Prefix, []time.Duration](o.MaxEntries)
	b.wide = newLRU[netip.Prefix, *wideFailures](wideEntries(o.MaxEntries))
	b.held = newLRU[netip.Prefix, heldTime](o.MaxEntries)
	b.wideHeld = newLRU[netip.Prefix, heldTime](wideEntries(o.MaxEntries))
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
	b.wide.resize(wideEntries(o.MaxEntries))
	b.held.resize(o.MaxEntries)
	b.wideHeld.resize(wideEntries(o.MaxEntries))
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
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.fail(ip, b.elapsed())
}

// Hold records that a connection of ip held a slot before login for
// held, and then ended without logging in. Each unit of such time, summed
// over the source's connections, is one failure of the source, and summed
// over the connections of its /48 one failure of the /48 (see wideBits),
// so that moving to another /64 does not escape it; what is left over is
// forgotten once nothing more was held for Within. One connection counts
// at most one unit: a client cannot hold a slot longer, so more is the
// server's own delay. It returns what it banned, as Fail.
func (b *BanTable) Hold(ip netip.Addr, held, unit time.Duration) (banned netip.Prefix, ok bool) {
	if held <= 0 || unit <= 0 {
		return netip.Prefix{}, false
	}
	held = min(held, unit)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.exempt(ip) {
		return netip.Prefix{}, false
	}
	now := b.elapsed()
	src := SourceKey(ip)
	wide, hasWide := wideKey(ip)
	if b.banned(src, now) || hasWide && b.banned(wide, now) {
		return netip.Prefix{}, false
	}
	srcBanned := b.accrue(b.held, src, held, unit, now) && b.record(src, now)
	if hasWide && b.accrue(b.wideHeld, wide, held, unit, now) && b.recordWide(wide, src, now) {
		if srcBanned {
			b.bans.remove(src)
		}
		return wide, true
	}
	if srcBanned {
		return src, true
	}
	return netip.Prefix{}, false
}

// accrue adds d, at most a unit, to the time key held, kept in l, and
// reports whether that completed a unit; b.mu must be held.
func (b *BanTable) accrue(l *lru[netip.Prefix, heldTime], key netip.Prefix, d, unit, now time.Duration) bool {
	h, found := l.get(key)
	if !found || now-h.at >= b.opts.Within || h.unit != unit {
		h = heldTime{unit: unit}
	}
	h.sum += d
	h.at = now
	full := h.sum >= unit
	if full {
		h.sum -= unit
	}
	if h.sum > 0 {
		l.put(key, h)
	} else {
		l.remove(key)
	}
	return full
}

// fail records a failure of ip at now; b.mu must be held.
func (b *BanTable) fail(ip netip.Addr, now time.Duration) (netip.Prefix, bool) {
	if b.exempt(ip) {
		return netip.Prefix{}, false
	}
	src := SourceKey(ip)
	wide, hasWide := wideKey(ip)
	if b.banned(src, now) || hasWide && b.banned(wide, now) {
		return netip.Prefix{}, false
	}
	srcBanned := b.record(src, now)
	if hasWide && b.recordWide(wide, src, now) {
		if srcBanned { // one ban, one entry: the /48 covers the /64
			b.bans.remove(src)
		}
		return wide, true
	}
	if srcBanned {
		return src, true
	}
	return netip.Prefix{}, false
}

// record counts a failure of a source at now and bans it once it has
// AfterFailures failures within the window; b.mu must be held.
func (b *BanTable) record(src netip.Prefix, now time.Duration) bool {
	times, _ := b.failures.get(src)
	keep := 0
	for keep < len(times) && now-times[keep] >= b.opts.Within {
		keep++
	}
	times = append(times[keep:], now)
	if len(times) < b.opts.AfterFailures {
		b.failures.put(src, times)
		return false
	}
	b.failures.remove(src)
	b.bans.put(src, now+b.opts.Duration)
	return true
}

// recordWide counts a failure of src for its /48 at now, and bans the
// /48 (see wideBits); b.mu must be held.
func (b *BanTable) recordWide(wide, src netip.Prefix, now time.Duration) bool {
	w, _ := b.wide.get(wide)
	if w == nil {
		w = &wideFailures{}
	}
	after := wideFactor * b.opts.AfterFailures
	w.add(src, now, b.opts.Within, after)
	if len(w.times) < after || w.distinct(now, b.opts.Within) < wideFactor {
		b.wide.put(wide, w)
		return false
	}
	b.wide.remove(wide)
	b.bans.put(wide, now+b.opts.Duration)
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
