// Package config loads and validates the service configuration from the environment.
package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"sweepy/internal/notes"
)

// Config holds the validated service configuration.
type Config struct {
	// OpenCreate lets anyone create notes on the public listener. Then CreateBaseURL equals
	// PublicBaseURL, and CreateListenAddr and CreateNetworks are not used.
	OpenCreate       bool
	PublicBaseURL    *url.URL
	CreateBaseURL    *url.URL
	PublicListenAddr string
	CreateListenAddr string
	DatabaseURL      string
	ContentDir       string
	DefaultTTL       int64 // seconds
	StorageQuota     int64 // bytes
	StorageMinFree   int64 // bytes

	// CreateNetworks may create notes. Empty means nobody.
	CreateNetworks []netip.Prefix
	// TrustedProxies may name the client in X-Forwarded-For.
	TrustedProxies []netip.Prefix
	CreateRate     int // requests per minute and client
	PublicRate     int // requests per minute and client
	MaxUploads     int // at the same time
}

// Load reads the configuration using getenv, which has the signature of os.Getenv.
// All problems are reported together. Values are never included in error messages,
// because DATABASE_URL contains a password.
func Load(getenv func(string) string) (Config, error) {
	var errs []error
	required := func(name string) string {
		v := getenv(name)
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
		return v
	}
	listenAddr := func(name, fallback string) string {
		v := getenv(name)
		if v == "" {
			return fallback
		}
		if _, _, err := net.SplitHostPort(v); err != nil {
			errs = append(errs, fmt.Errorf("%s must be host:port", name))
		}
		return v
	}
	number := func(name string, fallback, low, high int64) int64 {
		v := getenv(name)
		if v == "" {
			return fallback
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < low || n > high {
			errs = append(errs, fmt.Errorf("%s must be a whole number from %d to %d", name, low, high))
		}
		return n
	}
	networks := func(name string) []netip.Prefix {
		list, err := parseNetworks(getenv(name))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %w", name, err))
		}
		return list
	}
	baseURL := func(name string, optional bool) *url.URL {
		v := getenv(name)
		if v == "" {
			if !optional {
				required(name)
			}
			return nil
		}
		u, err := parseBaseURL(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %w", name, err))
			return nil
		}
		return u
	}

	var open bool
	switch getenv("CREATE_ACCESS") {
	case "", "network":
	case "public":
		open = true
	default:
		errs = append(errs, errors.New("CREATE_ACCESS must be network or public"))
	}

	cfg := Config{
		OpenCreate:       open,
		PublicBaseURL:    baseURL("PUBLIC_BASE_URL", false),
		CreateBaseURL:    baseURL("CREATE_BASE_URL", open),
		PublicListenAddr: listenAddr("PUBLIC_LISTEN_ADDR", "127.0.0.1:8080"),
		CreateListenAddr: listenAddr("CREATE_LISTEN_ADDR", "127.0.0.1:8081"),
		DatabaseURL:      required("DATABASE_URL"),
		ContentDir:       required("CONTENT_DIR"),
		DefaultTTL:       number("DEFAULT_TTL_SECONDS", 300, 1, notes.MaxTTL),
		StorageQuota:     number("STORAGE_QUOTA_BYTES", 5<<30, notes.MaxContainerSize, math.MaxInt64),
		StorageMinFree:   number("STORAGE_MIN_FREE_BYTES", 1<<30, 0, math.MaxInt64),
		CreateNetworks:   networks("CREATE_ALLOWED_NETWORKS"),
		TrustedProxies:   networks("TRUSTED_PROXIES"),
		CreateRate:       int(number("CREATE_RATE_PER_MINUTE", 60, 1, 100_000)),
		PublicRate:       int(number("PUBLIC_RATE_PER_MINUTE", 120, 1, 100_000)),
		MaxUploads:       int(number("MAX_CONCURRENT_UPLOADS", 16, 1, 10_000)),
	}
	same := cfg.PublicBaseURL != nil && cfg.CreateBaseURL != nil && cfg.PublicBaseURL.String() == cfg.CreateBaseURL.String()
	switch {
	case open && cfg.CreateBaseURL != nil && !same:
		errs = append(errs, errors.New("CREATE_BASE_URL must be empty or equal PUBLIC_BASE_URL when CREATE_ACCESS is public"))
	case open:
		// One listener serves everything, so the pages are of one origin.
		cfg.CreateBaseURL = cfg.PublicBaseURL
	case same:
		errs = append(errs, errors.New("PUBLIC_BASE_URL and CREATE_BASE_URL must differ"))
	}
	if !open && cfg.PublicListenAddr == cfg.CreateListenAddr {
		errs = append(errs, errors.New("PUBLIC_LISTEN_ADDR and CREATE_LISTEN_ADDR must differ"))
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// parseBaseURL accepts an origin only. Plain HTTP is limited to localhost names,
// because browsers disable Web Crypto on other insecure origins.
func parseBaseURL(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return nil, errors.New("must be an absolute URL")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(s, "#") || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("must contain only scheme, host and port")
	}
	for _, c := range u.Host {
		if c > 127 {
			return nil, errors.New("must use the ASCII (punycode) form of the host")
		}
	}
	defaultPort := ":443"
	switch u.Scheme {
	case "https":
	case "http":
		defaultPort = ":80"
		if !isLocalhost(u.Hostname()) {
			return nil, errors.New("must use https unless the host is localhost")
		}
	default:
		return nil, errors.New("must use http or https")
	}
	u.Path = ""
	// The form browsers use in the Host and Origin headers.
	u.Host = strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(u.Host), defaultPort), ":")
	return u, nil
}

// parseNetworks accepts addresses and networks separated by commas or spaces: the proxy reads
// the same list, and it takes spaces only. A network of all addresses is refused, because it
// would silently turn the check off.
func parseNetworks(s string) ([]netip.Prefix, error) {
	var list []netip.Prefix
	for item := range strings.FieldsFuncSeq(s, func(c rune) bool { return c == ',' || c == ' ' }) {
		p, err := netip.ParsePrefix(item)
		if err != nil {
			addr, addrErr := netip.ParseAddr(item)
			if addrErr != nil {
				return nil, errors.New("must list addresses and networks separated by commas or spaces")
			}
			p, err = addr.Prefix(addr.BitLen())
		}
		switch {
		case err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6():
			return nil, errors.New("must list plain IPv4 and IPv6 addresses and networks")
		case p.Bits() == 0:
			return nil, errors.New("must not contain a network of all addresses")
		case p != p.Masked():
			return nil, errors.New("must not contain a network with host bits set")
		}
		list = append(list, p)
	}
	return list, nil
}

func isLocalhost(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
