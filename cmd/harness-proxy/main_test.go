package main

import (
	"context"
	"errors"
	"flag"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alpha-omega-security/harness/container"
	"github.com/alpha-omega-security/harness/egress"
)

func TestParseProxyConfigFromSidecarEnv(t *testing.T) {
	env := map[string]string{}
	cfg := container.SidecarConfig{
		Token:     "tok",
		Allow:     []string{"api.example.test", "*.example.test"},
		APIPort:   "8080",
		HostPorts: []string{"11434", "1234"},
		GatewayIP: "192.0.2.9",
		Public:    true,
		Deny:      []netip.Prefix{netip.MustParsePrefix("203.0.113.7/32"), netip.MustParsePrefix("2001:db8::/64")},
	}
	for _, assignment := range container.SidecarEnv(cfg, egress.ListenFirstIface+":3128") {
		key, value, _ := strings.Cut(assignment, "=")
		env[key] = value
	}
	got, err := parseProxyConfig(nil, func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	if got.token != cfg.Token || got.apiHost != cfg.GatewayIP || got.apiPort != cfg.APIPort {
		t.Errorf("config = %+v", got)
	}
	if !slices.Equal(got.allow, cfg.Allow) || !slices.Equal(got.hostPorts, cfg.HostPorts) {
		t.Errorf("config = %+v", got)
	}
	if got.listen != egress.ListenFirstIface+":3128" {
		t.Errorf("listen = %q", got.listen)
	}
	if !got.public || !slices.Equal(got.deny, cfg.Deny) {
		t.Errorf("config = %+v", got)
	}
}

func TestParseProxyConfigPublic(t *testing.T) {
	getenv := func(string) string { return "" }
	got, err := parseProxyConfig([]string{"-token", "tok", "-public", "-deny", "203.0.113.0/24"}, getenv)
	if err != nil {
		t.Fatalf("public mode without an allowlist: %v", err)
	}
	if !got.public || !slices.Equal(got.deny, []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}) {
		t.Errorf("config = %+v", got)
	}
	if _, err := parseProxyConfig([]string{"-token", "tok", "-public", "-deny", "203.0.113.7"}, getenv); err == nil {
		t.Fatal("deny entry without a prefix length returned nil error")
	}
	badEnv := func(key string) string {
		if key == container.ProxyPublicEnv {
			return "yes please"
		}
		return ""
	}
	if _, err := parseProxyConfig([]string{"-token", "tok", "-allow", "api.example.test"}, badEnv); err == nil {
		t.Fatal("unparseable public env returned nil error")
	}
}

func TestParseProxyConfigValidation(t *testing.T) {
	getenv := func(string) string { return "" }
	if _, err := parseProxyConfig(nil, getenv); err == nil {
		t.Fatal("empty config returned nil error")
	}
	if _, err := parseProxyConfig([]string{"-token", "tok", "-allow", "api.example.test", "-api-port", "8080"}, getenv); err == nil {
		t.Fatal("api-port without api-host returned nil error")
	}
}

func TestRequiredCapability(t *testing.T) {
	const known = "--require-capability=" + egress.CapabilityDenyAPIConnect
	for _, tc := range []struct {
		name                string
		args                []string
		wantHelp, wantError bool
	}{
		{"supported", []string{known}, false, false},
		{"supported-help", []string{known, "-h"}, true, false},
		{"unknown", []string{"--require-capability=unknown"}, false, true},
		{"unknown-help", []string{"--require-capability=unknown", "-h"}, false, true},
		{"empty", []string{"--require-capability=", "-h"}, false, true},
		{"unknown-before-known", []string{"--require-capability=unknown", known, "-h"}, false, true},
		{"unknown-after-known", []string{known, "--require-capability=unknown", "-h"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(key string) string {
				switch key {
				case container.ProxyTokenEnv:
					return "token"
				case container.ProxyAllowEnv:
					return egress.HostGatewayAlias
				}
				return ""
			}
			_, err := parseProxyConfig(tc.args, getenv)
			if errors.Is(err, flag.ErrHelp) != tc.wantHelp || (err != nil && !errors.Is(err, flag.ErrHelp)) != tc.wantError {
				t.Fatalf("parse error = %v, wantHelp=%v wantError=%v", err, tc.wantHelp, tc.wantError)
			}
		})
	}
	if err := runProxy([]string{known, "-h"}); err != nil {
		t.Fatalf("supported smoke check: %v", err)
	}
	if err := runProxy([]string{"--require-capability=unknown", "-h"}); err == nil {
		t.Fatal("help hid an unsupported capability at the CLI entry point")
	}
}

func TestResolveListen(t *testing.T) {
	got, err := resolveListen(egress.ListenFirstIface+":3128", func() (string, error) { return "10.89.1.2", nil })
	if err != nil || got != "10.89.1.2:3128" {
		t.Errorf("resolveListen = %q, %v", got, err)
	}
	if _, err := resolveListen(egress.ListenFirstIface+":3128", func() (string, error) { return "", errors.New("no interface") }); err == nil {
		t.Fatal("resolution failure returned nil error")
	}
	got, err = resolveListen("127.0.0.1:3128", func() (string, error) { return "", errors.New("must not run") })
	if err != nil || got != "127.0.0.1:3128" {
		t.Errorf("explicit listen = %q, %v", got, err)
	}
}

func TestWaitUpstreamDNSRetries(t *testing.T) {
	attempts := 0
	err := waitUpstreamDNS(t.Context(), []string{"api.example.test"}, func(context.Context, []string) error {
		attempts++
		if attempts == 1 {
			return errors.New("egress network is not attached")
		}
		return nil
	}, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2", attempts)
	}
}

func TestWaitUpstreamDNSPreservesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	err := waitUpstreamDNS(ctx, []string{"api.example.test"}, func(context.Context, []string) error {
		cancel()
		return errors.New("resolver unavailable")
	}, time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}
