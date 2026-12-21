package gateway

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"code-bench/models"
)

func TestValidateModuleKey(t *testing.T) {
	validKeys := []string{"monitor", "archdoc", "ai_ops", "app-01", "ab"}
	for _, k := range validKeys {
		if err := ValidateModuleKey(k); err != nil {
			t.Errorf("expected key %q to be valid, got err: %v", k, err)
		}
	}

	invalidKeys := []string{
		"",
		"a",
		"1abc",
		"UpperCase",
		"has space",
		"has/slash",
		"api",
		"admin",
		"docs",
		"feedback",
		"uploads",
		"oauth2",
		"assets",
		"modelgate",
		"login",
		"logout",
		"health",
		"version",
		"static",
		"public",
		"favicon.svg",
		"version.json",
		"a12345678901234567890123456789012", // 33 chars
	}
	for _, k := range invalidKeys {
		if err := ValidateModuleKey(k); err == nil {
			t.Errorf("expected key %q to be rejected", k)
		}
	}
}

func TestValidateUpstreamURL_SSRFMatrix(t *testing.T) {
	origLookup := LookupIPFunc
	defer func() { LookupIPFunc = origLookup }()

	LookupIPFunc = func(host string) ([]net.IP, error) {
		switch host {
		case "metadata.evil":
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		case "safe.internal":
			return []net.IP{net.ParseIP("10.10.1.20")}, nil
		case "loopback.local":
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		default:
			return nil, &net.DNSError{Err: "no such host", Name: host}
		}
	}

	denyLoopback := true
	defaultCfg := models.GatewaySecurityConfig{
		DenyLoopbackForNonAdmin: &denyLoopback,
		AllowedSchemes:          []string{"http", "https"},
		BlockedPorts:            models.DefaultBlockedPorts,
	}

	blockedCases := []struct {
		name    string
		url     string
		isAdmin bool
		cfg     models.GatewaySecurityConfig
	}{
		{"empty url", "", true, defaultCfg},
		{"file scheme", "file:///etc/passwd", true, defaultCfg},
		{"ftp scheme", "ftp://10.0.0.1/file", true, defaultCfg},
		{"userinfo forbidden", "http://admin:pass@10.0.0.1:8080", true, defaultCfg},
		{"cloud metadata ipv4", "http://169.254.169.254/latest/meta-data/", true, defaultCfg},
		{"ipv4 mapped metadata", "http://[::ffff:169.254.169.254]/latest/meta-data/", true, defaultCfg},
		{"link local ipv6", "http://[fe80::1]:8080", true, defaultCfg},
		{"unspecified ipv4", "http://0.0.0.0:8080", true, defaultCfg},
		{"blocked postgres port", "http://10.0.0.10:5432", true, defaultCfg},
		{"blocked redis port", "http://10.0.0.10:6379", true, defaultCfg},
		{"blocked ssh port", "http://10.0.0.10:22", true, defaultCfg},
		{"non-admin loopback ip", "http://127.0.0.1:8090", false, defaultCfg},
		{"non-admin loopback ipv6", "http://[::1]:8090", false, defaultCfg},
		{"non-admin localhost", "http://localhost:8090", false, defaultCfg},
		{"dns resolves to metadata", "http://metadata.evil:8080", true, defaultCfg},
		{"non-admin dns resolves to loopback", "http://loopback.local:8090", false, defaultCfg},
		{"outside allowed_cidrs", "http://10.10.1.20:8090", true, models.GatewaySecurityConfig{
			DenyLoopbackForNonAdmin: &denyLoopback,
			AllowedCIDRs:            []string{"192.168.0.0/16"},
		}},
		{"outside allowed_hosts", "http://safe.internal:8090", true, models.GatewaySecurityConfig{
			DenyLoopbackForNonAdmin: &denyLoopback,
			AllowedHosts:            []string{"*.corp.example"},
		}},
	}

	for _, tc := range blockedCases {
		t.Run("blocked_"+tc.name, func(t *testing.T) {
			if _, err := ValidateUpstreamURL(tc.url, tc.cfg, tc.isAdmin); err == nil {
				t.Errorf("expected URL %q (admin=%v) to be blocked", tc.url, tc.isAdmin)
			}
		})
	}

	allowedCases := []struct {
		name    string
		url     string
		isAdmin bool
		cfg     models.GatewaySecurityConfig
	}{
		{"admin loopback ipv4", "http://127.0.0.1:8090", true, defaultCfg},
		{"admin internal ip", "http://10.10.1.20:8090", false, defaultCfg},
		{"safe dns", "https://safe.internal:8443", false, defaultCfg},
		{"matching cidr", "http://10.10.1.20:8090", true, models.GatewaySecurityConfig{
			AllowedCIDRs: []string{"10.10.0.0/16"},
		}},
		{"matching wildcard host", "http://safe.internal:8090", true, models.GatewaySecurityConfig{
			AllowedHosts: []string{"*.internal"},
		}},
	}

	for _, tc := range allowedCases {
		t.Run("allowed_"+tc.name, func(t *testing.T) {
			if _, err := ValidateUpstreamURL(tc.url, tc.cfg, tc.isAdmin); err != nil {
				t.Errorf("expected URL %q (admin=%v) to be allowed, got err: %v", tc.url, tc.isAdmin, err)
			}
		})
	}
}

func TestNewSafeHTTPClient_BlocksUnsafeRedirect(t *testing.T) {
	redirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer redirectServer.Close()

	client := NewSafeHTTPClient(models.GatewaySecurityConfig{}, true, 2*time.Second)
	resp, err := client.Get(redirectServer.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("expected redirect to metadata IP to be blocked")
	}
}
