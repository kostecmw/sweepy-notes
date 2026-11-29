package server

import (
	"net/netip"
	"sync"
	"time"
)

// maxClients limits the memory of a limiter. Clients above it share one allowance.
const maxClients = 50_000

// limiter gives every client a number of requests per minute, which may be used at once.
type limiter struct {
	perMinute float64
	now       func() time.Time

	mu sync.Mutex
	// Buckets unused for a whole minute are full again, so the older generation can be dropped.
	current, previous map[netip.Addr]bucket
	rotated           time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(perMinute int) *limiter {
	return &limiter{perMinute: float64(perMinute), now: time.Now, current: map[netip.Addr]bucket{}}
}

// allow takes one request. When it returns false, wait tells when to try again.
func (l *limiter) allow(client netip.Addr) (ok bool, wait time.Duration) {
	if client.Is6() {
		// One IPv6 client usually owns a whole /64.
		client = netip.PrefixFrom(client, 64).Masked().Addr()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	switch age := now.Sub(l.rotated); {
	case age >= 2*time.Minute:
		l.current, l.previous, l.rotated = map[netip.Addr]bucket{}, nil, now
	case age >= time.Minute:
		l.current, l.previous, l.rotated = map[netip.Addr]bucket{}, l.current, now
	}
	b, known := l.current[client]
	if !known {
		if len(l.current) >= maxClients {
			client = netip.Addr{}
			b, known = l.current[client]
		}
		if !known {
			b, known = l.previous[client]
		}
		if !known {
			b = bucket{l.perMinute, now}
		}
	}
	perSecond := l.perMinute / 60
	b.tokens = min(l.perMinute, b.tokens+now.Sub(b.at).Seconds()*perSecond)
	b.at = now
	if ok = b.tokens >= 1; ok {
		b.tokens--
	} else {
		wait = time.Duration((1 - b.tokens) / perSecond * float64(time.Second))
	}
	l.current[client] = b
	return ok, wait
}
