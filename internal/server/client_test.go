package server

import (
	"fmt"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func prefixes(list ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func TestClientAddr(t *testing.T) {
	proxies := prefixes("10.1.0.0/16", "fd00::/64")
	for name, tt := range map[string]struct {
		peer      string
		forwarded []string
		want      string
	}{
		"direct":                     {"192.0.2.1:5", nil, "192.0.2.1"},
		"direct IPv6":                {"[2001:db8::1]:5", nil, "2001:db8::1"},
		"zone":                       {"[fe80::1%eth0]:5", nil, "fe80::1"},
		"mapped":                     {"[::ffff:192.0.2.1]:5", nil, "192.0.2.1"},
		"untrusted peer is ignored":  {"192.0.2.1:5", []string{"10.0.0.1"}, "192.0.2.1"},
		"one proxy":                  {"10.1.0.1:5", []string{"192.0.2.1"}, "192.0.2.1"},
		"IPv6 proxy":                 {"[fd00::1]:5", []string{"2001:db8::1"}, "2001:db8::1"},
		"mapped proxy":               {"[::ffff:10.1.0.1]:5", []string{"192.0.2.1"}, "192.0.2.1"},
		"mapped client":              {"10.1.0.1:5", []string{"::ffff:192.0.2.1"}, "192.0.2.1"},
		"forged on the left":         {"10.1.0.1:5", []string{"10.9.0.1, 192.0.2.1"}, "192.0.2.1"},
		"forged proxy on the left":   {"10.1.0.1:5", []string{"10.1.0.2, 192.0.2.1"}, "192.0.2.1"},
		"forged in a separate line":  {"10.1.0.1:5", []string{"10.9.0.1", "192.0.2.1"}, "192.0.2.1"},
		"two proxies":                {"10.1.0.1:5", []string{"192.0.2.1, 10.1.0.2"}, "192.0.2.1"},
		"proxy does not name client": {"10.1.0.1:5", nil, "invalid IP"},
		"empty":                      {"10.1.0.1:5", []string{""}, "invalid IP"},
		"only proxies":               {"10.1.0.1:5", []string{"10.1.0.2"}, "invalid IP"},
		"garbage":                    {"10.1.0.1:5", []string{"192.0.2.1, unknown"}, "invalid IP"},
		"address with port":          {"10.1.0.1:5", []string{"192.0.2.1:80"}, "invalid IP"},
		"trailing comma":             {"10.1.0.1:5", []string{"192.0.2.1,"}, "invalid IP"},
		"no address":                 {"@", nil, "invalid IP"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = tt.peer
			r.Header["X-Forwarded-For"] = tt.forwarded
			if got := clientAddr(r, proxies).String(); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1e9, 0)
	l := newLimiter(60)
	l.now = func() time.Time { return now }
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	take := func(addr netip.Addr, want int) {
		t.Helper()
		got := 0
		for range want + 5 {
			if ok, wait := l.allow(addr); ok {
				got++
			} else if wait <= 0 || wait > time.Second {
				t.Errorf("wait %v", wait)
			}
		}
		if got != want {
			t.Errorf("%v: %d allowed, want %d", addr, got, want)
		}
	}
	take(a, 60)
	take(b, 60) // clients are independent
	now = now.Add(10 * time.Second)
	take(a, 10)
	// A change of generations neither resets nor loses the allowance.
	now = now.Add(51 * time.Second)
	take(a, 51)
	now = now.Add(time.Second)
	take(a, 1)
	take(b, 60)
	now = now.Add(time.Hour)
	take(a, 60)

	// One IPv6 network is one client.
	take(netip.MustParseAddr("2001:db8::1"), 60)
	take(netip.MustParseAddr("2001:db8::2"), 0)
	take(netip.MustParseAddr("2001:db8:0:1::1"), 60)
}

func TestLimiterMemory(t *testing.T) {
	now := time.Unix(1e9, 0)
	l := newLimiter(60)
	l.now = func() time.Time { return now }
	allowed := 0
	for i := range maxClients + 1000 {
		addr := netip.MustParseAddr(fmt.Sprintf("10.%d.%d.%d", i>>16, i>>8&255, i&255))
		if ok, _ := l.allow(addr); ok {
			allowed++
		}
	}
	if len(l.current) != maxClients+1 || allowed != maxClients+60 {
		t.Errorf("%d buckets, %d allowed", len(l.current), allowed)
	}
	if ok, _ := l.allow(netip.MustParseAddr("10.0.0.1")); !ok {
		t.Error("a known client lost its own allowance")
	}
	now = now.Add(2 * time.Minute)
	l.allow(netip.MustParseAddr("10.0.0.1"))
	if n := len(l.current) + len(l.previous); n != 1 {
		t.Errorf("%d buckets after two minutes", n)
	}
}
