package config

import (
	"fmt"
	"maps"
	"strings"
	"testing"
)

func validEnv() map[string]string {
	return map[string]string{
		"PUBLIC_BASE_URL": "http://sweepy.localhost:8080",
		"CREATE_BASE_URL": "http://create.sweepy.localhost:8081",
		"DATABASE_URL":    "postgres://sweepy:hunter2@db/sweepy",
		"CONTENT_DIR":     "/content",
	}
}

func load(env map[string]string) (Config, error) {
	return Load(func(k string) string { return env[k] })
}

func TestLoadValid(t *testing.T) {
	cfg, err := load(validEnv())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicListenAddr != "127.0.0.1:8080" || cfg.CreateListenAddr != "127.0.0.1:8081" {
		t.Errorf("defaults must listen on loopback only: %q, %q", cfg.PublicListenAddr, cfg.CreateListenAddr)
	}
	if got := cfg.PublicBaseURL.String(); got != "http://sweepy.localhost:8080" {
		t.Errorf("PublicBaseURL = %q", got)
	}
	if len(cfg.CreateNetworks) != 0 || len(cfg.TrustedProxies) != 0 {
		t.Error("creation must be denied and proxies untrusted by default")
	}
	if cfg.DefaultTTL != 300 {
		t.Errorf("DefaultTTL = %d, want 5 minutes", cfg.DefaultTTL)
	}
}

func TestLoadNetworks(t *testing.T) {
	env := validEnv()
	env["CREATE_ALLOWED_NETWORKS"] = " 10.0.0.0/8,192.0.2.7 , fd00::/8, 10.1.0.1  10.2.0.1"
	cfg, err := load(env)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(cfg.CreateNetworks); got != "[10.0.0.0/8 192.0.2.7/32 fd00::/8 10.1.0.1/32 10.2.0.1/32]" {
		t.Error(got)
	}
}

func TestBaseURLMatchesBrowserOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.com:443/": "https://example.com",
		"https://example.com:8443": "https://example.com:8443",
		"https://example.com:80":   "https://example.com:80",
		"http://localhost:80":      "http://localhost",
		"http://[::1]:80":          "http://[::1]",
		"https://example.com:":     "https://example.com",
	} {
		u, err := parseBaseURL(in)
		if err != nil || u.String() != want {
			t.Errorf("%s: %v, %v; want %s", in, u, err, want)
		}
	}
}

func TestLoadInvalid(t *testing.T) {
	tests := map[string]struct{ key, value, want string }{
		"missing public URL": {"PUBLIC_BASE_URL", "", "PUBLIC_BASE_URL is required"},
		"missing database":   {"DATABASE_URL", "", "DATABASE_URL is required"},
		"missing content":    {"CONTENT_DIR", "", "CONTENT_DIR is required"},
		"relative URL":       {"PUBLIC_BASE_URL", "sweepy", "absolute"},
		"plain HTTP":         {"PUBLIC_BASE_URL", "http://sweepy.example.com", "https"},
		"lookalike host":     {"PUBLIC_BASE_URL", "http://localhost.example.com", "https"},
		"other scheme":       {"PUBLIC_BASE_URL", "ftp://localhost", "http or https"},
		"path":               {"PUBLIC_BASE_URL", "https://example.com/x", "only scheme"},
		"query":              {"PUBLIC_BASE_URL", "https://example.com?x=1", "only scheme"},
		"fragment":           {"PUBLIC_BASE_URL", "https://example.com#x", "only scheme"},
		"user info":          {"PUBLIC_BASE_URL", "https://a:b@example.com", "only scheme"},
		"same URLs":          {"CREATE_BASE_URL", "http://SWEEPY.localhost:8080/", "must differ"},
		"same listeners":     {"CREATE_LISTEN_ADDR", "127.0.0.1:8080", "must differ"},
		"zero TTL":           {"DEFAULT_TTL_SECONDS", "0", "whole number"},
		"fractional TTL":     {"DEFAULT_TTL_SECONDS", "1.5", "whole number"},
		"overflowing TTL":    {"DEFAULT_TTL_SECONDS", "99999999999999999999", "whole number"},
		"TTL above protocol": {"DEFAULT_TTL_SECONDS", "1000000000000", "whole number"},
		"tiny quota":         {"STORAGE_QUOTA_BYTES", "1000", "whole number"},
		"negative free":      {"STORAGE_MIN_FREE_BYTES", "-1", "whole number"},
		"all IPv4":           {"CREATE_ALLOWED_NETWORKS", "10.0.0.0/8, 0.0.0.0/0", "all addresses"},
		"all IPv6":           {"TRUSTED_PROXIES", "::/0", "all addresses"},
		"host bits":          {"CREATE_ALLOWED_NETWORKS", "10.0.0.1/8", "host bits"},
		"mapped address":     {"TRUSTED_PROXIES", "::ffff:10.0.0.1", "plain"},
		"network name":       {"TRUSTED_PROXIES", "proxy", "separated by commas"},
		"zero rate":          {"PUBLIC_RATE_PER_MINUTE", "0", "whole number"},
		"zero uploads":       {"MAX_CONCURRENT_UPLOADS", "0", "whole number"},
		"unicode host":       {"PUBLIC_BASE_URL", "https://пример.рф", "punycode"},
		"bad listener":       {"PUBLIC_LISTEN_ADDR", "8080", "host:port"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			env := maps.Clone(validEnv())
			env[tt.key] = tt.value
			_, err := load(env)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Error("error must not reveal the database password")
			}
		})
	}
}

func TestLoadOpenCreate(t *testing.T) {
	for name, createURL := range map[string]string{"empty": "", "same": "http://sweepy.localhost:8080/"} {
		env := validEnv()
		env["CREATE_ACCESS"] = "public"
		env["CREATE_BASE_URL"] = createURL
		env["CREATE_LISTEN_ADDR"] = "127.0.0.1:8080" // not used
		cfg, err := load(env)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !cfg.OpenCreate || cfg.CreateBaseURL.String() != cfg.PublicBaseURL.String() {
			t.Errorf("%s: open = %v, create URL = %v", name, cfg.OpenCreate, cfg.CreateBaseURL)
		}
	}

	env := validEnv()
	env["CREATE_ACCESS"] = "public"
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "equal PUBLIC_BASE_URL") {
		t.Errorf("another create URL: %v", err)
	}
	env["CREATE_ACCESS"] = "everyone"
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "network or public") {
		t.Errorf("unknown access: %v", err)
	}
	env = validEnv()
	env["CREATE_ACCESS"] = "network"
	env["CREATE_BASE_URL"] = ""
	if _, err := load(env); err == nil || !strings.Contains(err.Error(), "CREATE_BASE_URL is required") {
		t.Errorf("network without a create URL: %v", err)
	}
	if cfg, err := load(validEnv()); err != nil || cfg.OpenCreate {
		t.Errorf("default: open = %v, %v", cfg.OpenCreate, err)
	}
}
