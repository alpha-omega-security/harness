package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestPublicHelpers(t *testing.T) {
	token := NewToken()
	if len(token) != 32 {
		t.Errorf("NewToken() length = %d", len(token))
	}
	if _, err := hex.DecodeString(token); err != nil {
		t.Errorf("NewToken() = %q: %v", token, err)
	}

	if err := VerifyUpstreamDNS(t.Context(), []string{HostGatewayAlias}); err != nil {
		t.Errorf("VerifyUpstreamDNS() = %v", err)
	}

	if ip, err := FirstIfaceIPv4(); err == nil {
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.To4() == nil {
			t.Errorf("FirstIfaceIPv4() = %q", ip)
		}
	}

	if _, err := Start(&Proxy{Log: quietLog()}); err == nil {
		t.Error("Start with no Token should refuse (open relay on all interfaces)")
	}
	if err := Serve(&Proxy{Log: quietLog()}, "127.0.0.1:0"); err == nil {
		t.Error("Serve with no Token should refuse")
	}

	port, err := Start(&Proxy{Log: quietLog(), Token: token})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get("http://127.0.0.1:" + strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
}

func TestHardenedEgressAllow_minimalSurface(t *testing.T) {
	// HardenedAllow is harness-neutral: it must allow only the
	// host skill API. The harness's own model-API hosts (e.g.
	// *.anthropic.com for claude) are layered on at startup, so they
	// must NOT appear in the static list -- a non-claude harness would
	// otherwise inherit anthropic by accident. Adding a new entry here
	// is a deliberate widening of the hardened surface and should not
	// happen accidentally.
	allow := HardenedAllow
	if !HostAllowed(allow, HostGatewayAlias) {
		t.Errorf("hardened blocked %s", HostGatewayAlias)
	}
	if HostAllowed(allow, "api.anthropic.com") {
		t.Errorf("hardened static list still contains anthropic; that belongs in ClaudeHarness.EgressHosts")
	}
	for _, host := range []string{
		"packages.ecosyste.ms",
		"github.com",
		"registry.npmjs.org",
		"pypi.org",
		"osv.dev",
	} {
		if HostAllowed(allow, host) {
			t.Errorf("hardened allowed %s, must not", host)
		}
	}
}

func TestHostAllowed(t *testing.T) {
	allow := []string{
		"api.anthropic.com",
		"*.ecosyste.ms",
		"GitHub.com",
		HostGatewayAlias,
	}
	cases := []struct {
		host string
		want bool
	}{
		{"api.anthropic.com", true},
		{"API.Anthropic.com", true},
		{"anthropic.com", false},
		{"packages.ecosyste.ms", true},
		{"repos.ecosyste.ms", true},
		{"ecosyste.ms", false},
		{"evil.ecosyste.ms.attacker.net", false},
		{"github.com", true},
		{"gist.github.com", false},
		{"host.docker.internal", true},
		{"example.org", false},
	}
	for _, tc := range cases {
		if got := HostAllowed(allow, tc.host); got != tc.want {
			t.Errorf("HostAllowed(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestSplitTargetDefaultsPort(t *testing.T) {
	h, p := splitTarget("example.com")
	if h != "example.com" || p != "443" {
		t.Errorf("got %q %q", h, p)
	}
	h, p = splitTarget("example.com:8443")
	if h != "example.com" || p != "8443" {
		t.Errorf("got %q %q", h, p)
	}
}

func TestDialTargetRewritesGatewayAlias(t *testing.T) {
	// The in-process host proxy (GatewayDialHost unset) rewrites the alias to
	// 127.0.0.1, which is the host's own loopback where the web server listens.
	host := &Proxy{}
	if got := host.dialTarget(HostGatewayAlias, "8080"); got != "127.0.0.1:8080" {
		t.Errorf("got %q", got)
	}
	if got := host.dialTarget("Host.Docker.Internal", "9090"); got != "127.0.0.1:9090" {
		t.Errorf("case-insensitive rewrite failed: %q", got)
	}
	if got := host.dialTarget("api.anthropic.com", "443"); got != "api.anthropic.com:443" {
		t.Errorf("got %q", got)
	}
}

func TestEgressProxyDialTargetRewritesAPIHosts(t *testing.T) {
	p := &Proxy{}
	if got := p.dialTarget(HostGatewayAlias, "8080"); got != "127.0.0.1:8080" {
		t.Errorf("got %q", got)
	}
	if got := p.dialTarget("Host.Docker.Internal", "9090"); got != "127.0.0.1:9090" {
		t.Errorf("case-insensitive rewrite failed: %q", got)
	}

	p = &Proxy{APIHosts: []string{"192.168.64.1"}}
	if got := p.dialTarget("192.168.64.1", "8080"); got != "127.0.0.1:8080" {
		t.Errorf("custom API host rewrite failed: %q", got)
	}
	if got := p.dialTarget("api.anthropic.com", "443"); got != "api.anthropic.com:443" {
		t.Errorf("got %q", got)
	}
}

func TestDialTargetSidecarUsesGatewayDialHost(t *testing.T) {
	// The sidecar cannot use 127.0.0.1 -- that is its own loopback, not the
	// host's -- so it sets GatewayDialHost to the egress-network host-gateway
	// IPv4 and the alias resolves there instead.
	side := &Proxy{GatewayDialHost: "192.0.2.7"}
	if got := side.dialTarget(HostGatewayAlias, "8080"); got != "192.0.2.7:8080" {
		t.Errorf("sidecar alias rewrite: got %q, want 192.0.2.7:8080", got)
	}
	// Non-alias hosts are unaffected by GatewayDialHost.
	if got := side.dialTarget("api.anthropic.com", "443"); got != "api.anthropic.com:443" {
		t.Errorf("non-alias host must dial as-is: got %q", got)
	}
}

func TestEgressProxy_RequiresAuth(t *testing.T) {
	p := &Proxy{Allow: []string{"example.com"}, Token: "sekrit", Log: quietLog()}
	r := httptest.NewRequest(http.MethodConnect, "example.com:443", nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusProxyAuthRequired {
		t.Fatalf("no auth: got %d, want 407", w.Code)
	}

	r = httptest.NewRequest(http.MethodConnect, "example.com:443", nil)
	r.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x:wrong")))
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusProxyAuthRequired {
		t.Fatalf("wrong token: got %d, want 407", w.Code)
	}
}

func TestEgressProxy_ForwardDenied(t *testing.T) {
	p := &Proxy{Allow: []string{"allowed.test"}, Log: quietLog()}
	r := httptest.NewRequest("GET", "http://denied.test/foo", nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", w.Code)
	}
}

func TestEgressProxy_LogsAllowAndDenyDecisions(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	host, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	var logs strings.Builder
	p := &Proxy{
		Allow:           []string{HostGatewayAlias},
		APIPort:         port,
		GatewayDialHost: host,
		Log:             slog.New(slog.NewTextHandler(&logs, nil)),
	}
	allowed := httptest.NewRequest(http.MethodGet, "http://"+net.JoinHostPort(HostGatewayAlias, port)+"/", nil)
	p.ServeHTTP(httptest.NewRecorder(), allowed)
	denied := httptest.NewRequest(http.MethodGet, "http://blocked.test/", nil)
	p.ServeHTTP(httptest.NewRecorder(), denied)

	got := logs.String()
	for _, want := range []string{`msg="egress allowed"`, `msg="egress denied"`} {
		if !strings.Contains(got, want) {
			t.Errorf("proxy log missing %q: %s", want, got)
		}
	}
}

func TestEgressProxy_DeniesNonPublicResolvedIP(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "10.0.0.1"} {
		for _, method := range []string{http.MethodConnect, http.MethodGet} {
			t.Run(host+"/"+method, func(t *testing.T) {
				p := &Proxy{Allow: []string{host}, Log: quietLog()}
				target := net.JoinHostPort(host, "8080")
				var r *http.Request
				if method == http.MethodConnect {
					r = httptest.NewRequest(method, target, nil)
				} else {
					r = httptest.NewRequest(method, "http://"+target+"/private", nil)
				}
				w := httptest.NewRecorder()
				p.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					t.Fatalf("got %d: %s, want 403", w.Code, w.Body)
				}
				if got, want := strings.TrimSpace(w.Body.String()), "egress to "+host+" is not on the allowlist"; got != want {
					t.Fatalf("body = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestEgressProxy_APIHostGatewayExemptionStillConnects(t *testing.T) {
	// Upstream stands in for a local API on 127.0.0.1.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Upstream", "yes")
		_, _ = io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	p := &Proxy{Allow: []string{HostGatewayAlias}, APIPort: port, Log: quietLog()}
	target := "http://" + net.JoinHostPort(HostGatewayAlias, port) + "/api/ping"
	r := httptest.NewRequest("GET", target, nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
	if w.Header().Get("X-Upstream") != "yes" {
		t.Errorf("upstream header not copied through")
	}
	if !strings.Contains(w.Body.String(), "/api/ping") {
		t.Errorf("body = %q", w.Body.String())
	}
}

func TestEgressProxy_SidecarForwardDialsGatewayHost(t *testing.T) {
	// In sidecar mode the proxy reaches the host skill API not on its own
	// loopback but at GatewayDialHost (the egress-network host-gateway IPv4).
	// Stand the upstream up on 127.0.0.1 and point GatewayDialHost at it to
	// prove the alias is rewritten to GatewayDialHost rather than hard-coded.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "sidecar "+r.URL.Path)
	}))
	defer upstream.Close()
	host, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	p := &Proxy{Allow: []string{HostGatewayAlias}, APIPort: port, GatewayDialHost: host, Log: quietLog()}
	target := "http://" + net.JoinHostPort(HostGatewayAlias, port) + "/api/ping"
	r := httptest.NewRequest("GET", target, nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), "/api/ping") {
		t.Errorf("body = %q", w.Body.String())
	}
}

func TestEgressProxy_ForwardAllowedRewritesCustomAPIHost(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Upstream", "yes")
		_, _ = io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer upstream.Close()
	_, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	const apiHost = "192.168.64.1"
	p := &Proxy{Allow: []string{apiHost}, APIHosts: []string{apiHost}, APIPort: port, Log: quietLog()}
	target := "http://" + net.JoinHostPort(apiHost, port) + "/api/ping"
	r := httptest.NewRequest("GET", target, nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body)
	}
	if w.Header().Get("X-Upstream") != "yes" {
		t.Errorf("upstream header not copied through")
	}
}

func TestWaitHostAPIReachable_Reachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Any status proves a server answered -- pick a non-200 to make the
		// point that the status is irrelevant to reachability.
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	host, port, _ := net.SplitHostPort(srv.Listener.Addr().String())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := WaitHostAPIReachable(ctx, host, port); err != nil {
		t.Fatalf("reachable server reported unreachable: %v", err)
	}
}

func TestServeEgressProxy(t *testing.T) {
	// Grab a free port, then hand it to Serve and confirm it actually
	// listens and serves the Proxy handler: a bare request gets 407 because
	// the proxy requires Proxy-Authorization.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	p := &Proxy{Allow: []string{"example.com"}, Token: "tok", Log: quietLog()}
	go func() { _ = Serve(p, addr) }() // no graceful stop; dies with the test binary

	client := &http.Client{Timeout: time.Second}
	var resp *http.Response
	for range 100 {
		if resp, err = client.Get("http://" + addr + "/"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("Serve never came up on %s: %v", addr, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Errorf("Serve handler not wired: got %d, want 407", resp.StatusCode)
	}
}

func TestDNSCandidates(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{[]string{HostGatewayAlias}, nil},                        // only the host alias: nothing upstream
		{[]string{"Host.Docker.Internal"}, nil},                  // case-insensitive drop
		{[]string{"*.anthropic.com"}, []string{"anthropic.com"}}, // wildcard -> parent
		{[]string{"github.com"}, []string{"github.com"}},         // apex as-is
		{[]string{"*.anthropic.com", HostGatewayAlias, "OSV.dev"}, // mix; lowercased
			[]string{"anthropic.com", "osv.dev"}},
	}
	for _, c := range cases {
		if got := dnsCandidates(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("dnsCandidates(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestVerifyUpstreamDNS(t *testing.T) {
	resolves := func(context.Context, string) ([]string, error) { return []string{"1.2.3.4"}, nil }
	nxdomain := func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	unreachable := func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "connection refused", IsTemporary: true}
	}
	mustNotCall := func(context.Context, string) ([]string, error) {
		t.Helper()
		t.Fatal("lookup should not be called when there are no candidates")
		return nil, nil
	}
	ctx := context.Background()

	// No upstreams to prove (only the host alias) -> pass without looking up.
	if err := verifyUpstreamDNS(ctx, []string{HostGatewayAlias}, mustNotCall); err != nil {
		t.Errorf("no-candidate case: %v", err)
	}
	// A name that resolves -> the resolver works.
	if err := verifyUpstreamDNS(ctx, []string{"*.anthropic.com"}, resolves); err != nil {
		t.Errorf("resolves case: %v", err)
	}
	// Every candidate NXDOMAINs -> a resolver that answers but can't forward
	// externally (e.g. an --internal aardvark); fail closed (it would 502 mid-scan).
	if err := verifyUpstreamDNS(ctx, []string{"*.anthropic.com"}, nxdomain); err == nil {
		t.Error("all-NXDOMAIN must fail closed (non-forwarding resolver)")
	}
	// NXDOMAIN on one candidate but a real resolution on another -> pass.
	nxCalls := 0
	nxThenResolve := func(c context.Context, h string) ([]string, error) {
		nxCalls++
		if nxCalls == 1 {
			return nxdomain(c, h)
		}
		return resolves(c, h)
	}
	if err := verifyUpstreamDNS(ctx, []string{"*.anthropic.com", "osv.dev"}, nxThenResolve); err != nil {
		t.Errorf("a real resolution after an NXDOMAIN should pass: %v", err)
	}
	// Every candidate hits an unreachable resolver -> fail closed.
	if err := verifyUpstreamDNS(ctx, []string{"*.anthropic.com", "osv.dev"}, unreachable); err == nil {
		t.Error("expected a fail-closed error when the resolver is unreachable")
	}
	// First unreachable, second resolves -> pass (tries them all).
	calls := 0
	firstFailsThenResolves := func(c context.Context, h string) ([]string, error) {
		calls++
		if calls == 1 {
			return unreachable(c, h)
		}
		return resolves(c, h)
	}
	if err := verifyUpstreamDNS(ctx, []string{"*.anthropic.com", "osv.dev"}, firstFailsThenResolves); err != nil {
		t.Errorf("should pass when a later candidate resolves: %v", err)
	}
}

func TestWaitHostAPIReachable_FailsClosed(t *testing.T) {
	// Bind then immediately release a port so the address is guaranteed to
	// refuse: the probe must fail closed within the context deadline rather
	// than hang or report success.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := WaitHostAPIReachable(ctx, host, port); err == nil {
		t.Fatal("expected an unreachable error, got nil")
	}
}

// TestEgressProxy_ConnectEndToEnd exercises the full path the container
// runner uses: a real listener, Proxy-Authorization in the proxy URL,
// CONNECT tunnel, then a TLS request over it. The API alias is rewritten to
// the local httptest TLS server, exercising the intentional gateway exemption.
func TestEgressProxy_ConnectEndToEnd(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "tunnelled")
	}))
	defer upstream.Close()
	_, upstreamPort, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	token := "tok"
	p := &Proxy{Allow: []string{HostGatewayAlias}, Token: token, APIPort: "1", HostPorts: []string{upstreamPort}, Log: quietLog()}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	pu, _ := url.Parse(proxySrv.URL)
	pu.User = url.UserPassword("harness", token)
	tr := &http.Transport{
		Proxy:           http.ProxyURL(pu),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	client := &http.Client{Transport: tr}

	target := "https://" + net.JoinHostPort(HostGatewayAlias, upstreamPort)
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("get via proxy: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "tunnelled" {
		t.Fatalf("status=%d body=%q", resp.StatusCode, body)
	}

	// And a host not on the allowlist must be refused at CONNECT time.
	// Drop the pooled tunnel from the allowed request first so the
	// transport actually re-CONNECTs.
	tr.CloseIdleConnections()
	p.Allow = []string{"somewhere.else"}
	_, err = client.Get(target)
	if err == nil {
		t.Fatalf("expected CONNECT to be refused for non-allowlisted host")
	}
}

func TestEgressProxy_HostPortsReachLoopbackService(t *testing.T) {
	// A local model server (Ollama, LM Studio) listens on the host loopback.
	// HostPorts opens exactly that port on the gateway alias, alongside the
	// caller's own APIPort, and the request is rewritten to 127.0.0.1:<port>.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "local-model")
	}))
	defer upstream.Close()
	_, modelPort, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	p := &Proxy{
		Allow:     []string{HostGatewayAlias},
		APIPort:   "8080",
		HostPorts: []string{modelPort},
		Log:       quietLog(),
	}
	target := "http://" + net.JoinHostPort(HostGatewayAlias, modelPort) + "/v1/chat"
	r := httptest.NewRequest("GET", target, nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "local-model" {
		t.Fatalf("host port forward: got %d %q", w.Code, w.Body.String())
	}

	// A port that is neither APIPort nor in HostPorts stays closed.
	r = httptest.NewRequest(http.MethodConnect, HostGatewayAlias+":22", nil)
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("unlisted host port: got %d, want 403", w.Code)
	}

	// HostPorts alone (APIPort unset) is a deliberate grant, not the
	// zero-value fail-closed path.
	p = &Proxy{Allow: []string{HostGatewayAlias}, HostPorts: []string{"11434"}, Log: quietLog()}
	r = httptest.NewRequest(http.MethodConnect, HostGatewayAlias+":11434", nil)
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code == http.StatusForbidden {
		t.Fatalf("HostPorts-only grant refused: %s", w.Body)
	}

	// Zero-value: neither APIPort nor HostPorts — every gateway port denied.
	p = &Proxy{Allow: []string{HostGatewayAlias}, Log: quietLog()}
	r = httptest.NewRequest(http.MethodConnect, HostGatewayAlias+":11434", nil)
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("zero-value gateway port: got %d, want 403", w.Code)
	}
}

func TestEgressProxy_DeniesGatewayOnWrongPort(t *testing.T) {
	p := &Proxy{
		Allow:   []string{HostGatewayAlias},
		APIPort: "8080",
		Log:     quietLog(),
	}

	// The API port is forward-only, even though it passes the port allowlist.
	r := httptest.NewRequest(http.MethodConnect, HostGatewayAlias+":8080", nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("CONNECT to API port: got %d, want 403", w.Code)
	}

	// CONNECT to a different port should be denied
	r = httptest.NewRequest(http.MethodConnect, HostGatewayAlias+":9090", nil)
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("CONNECT to non-API port: got %d, want 403", w.Code)
	}

	// Forward (non-CONNECT) to a different port should also be denied
	r = httptest.NewRequest("GET", "http://"+HostGatewayAlias+":9090/secrets", nil)
	w = httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("forward to non-API port: got %d, want 403", w.Code)
	}
}

func TestEgressIPControl_AllowsPublicIPOnNonstandardPort(t *testing.T) {
	control := egressIPControl(false)
	for _, host := range []string{"8.8.8.8", "2001:4860:4860::8888"} {
		if err := control("tcp", net.JoinHostPort(host, "8443"), nil); err != nil {
			t.Fatalf("public IP %s on a non-standard port denied: %v", host, err)
		}
	}
}

func TestEgressIPControl_DeniesNonPublicRanges(t *testing.T) {
	control := egressIPControl(false)
	for _, host := range []string{
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.0.1",
		"100.64.0.1",
		"fd00::1",
		"169.254.1.1",
		"fe80::1",
		"0.0.0.0",
		"0.1.2.3",         // 0.0.0.0/8, not just the unspecified address
		"64:ff9b::7f00:1", // NAT64 → 127.0.0.1
		"::ffff:0:7f00:1", // RFC 2765 IPv4-translated (deprecated)
		"fec0::1",         // site-local (deprecated)
		"::",
		"224.0.0.1",
		"ff02::1",
		"198.18.0.1",      // RFC 2544 benchmarking
		"240.0.0.1",       // reserved
		"255.255.255.255", // limited broadcast
		"192.0.0.1",       // IETF protocol assignments
		"2002:7f00:1::1",  // 6to4 embedding 127.0.0.1
		"2001::1",         // Teredo
		"64:ff9b:1::1",    // local-use NAT64
	} {
		t.Run(host, func(t *testing.T) {
			if err := control("tcp", net.JoinHostPort(host, "443"), nil); err == nil {
				t.Fatalf("non-public IP %s was allowed", host)
			}
		})
	}
}

func TestProxyURLForHostShape(t *testing.T) {
	got := ProxyURL("abc", HostGatewayAlias, 1234)
	want := "http://harness:abc@host.docker.internal:1234"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}

	got = ProxyURL("abc", "192.168.64.1", 1234)
	want = "http://harness:abc@192.168.64.1:1234"
	if got != want {
		t.Errorf("custom host got %q want %q", got, want)
	}
}

func TestProxyURLForEndpointShape(t *testing.T) {
	// The sidecar is addressed by container name on the --internal network.
	got := EndpointURL("abc", "harness-proxy-7:3128")
	want := "http://harness:abc@harness-proxy-7:3128"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestDefaultEgressAllowCoversSkillHosts(t *testing.T) {
	// DefaultAllow is harness-neutral; the model-API hosts come
	// from Harness.EgressHosts and are layered on at startup. This test
	// covers the static list only -- api.anthropic.com belonging in the
	// claude harness is asserted by TestClaudeHarness_binaryGuideEgress.
	for _, h := range []string{
		"packages.ecosyste.ms",
		"repos.ecosyste.ms",
		"advisories.ecosyste.ms",
		"commits.ecosyste.ms",
		"issues.ecosyste.ms",
		"github.com",
		"release-assets.githubusercontent.com",
		"gitlab.com",
		"registry.npmjs.org",
		"api.npmjs.org",
		"www.npmjs.com",
		"pypi.org",
		"pypistats.org",
		"rubygems.org",
		"crates.io",
		"pkg.go.dev",
		"packagist.org",
		"hex.pm",
		"api.nuget.org",
		"www.nuget.org",
		"repo.maven.apache.org",
		"central.sonatype.com",
		"anaconda.org",
		"trunk.cocoapods.org",
		"swiftpackageindex.com",
		"www.swift.org",
		"download.swift.org",
		"metacpan.org",
		"cpan.metacpan.org",
		"www.cpan.org",
		"opam.ocaml.org",
		"cran.r-project.org",
		"formulae.brew.sh",
		"pub.dev",
		"center.conan.io",
		"semgrep.dev",
		HostGatewayAlias,
	} {
		if !HostAllowed(DefaultAllow, h) {
			t.Errorf("default allowlist missing %q", h)
		}
	}
	if HostAllowed(DefaultAllow, "evil.example.net") {
		t.Errorf("default allowlist should not match arbitrary hosts")
	}
}

func TestFirstIfaceIPv4(t *testing.T) {
	ipv4 := func(s string) net.Addr { return &net.IPNet{IP: net.ParseIP(s), Mask: net.CIDRMask(24, 32)} }
	ipv6 := func(s string) net.Addr { return &net.IPNet{IP: net.ParseIP(s), Mask: net.CIDRMask(64, 128)} }
	lo := ifaceAddrs{flags: net.FlagUp | net.FlagLoopback, addrs: []net.Addr{ipv4("127.0.0.1")}}

	cases := []struct {
		name    string
		ifaces  []ifaceAddrs
		want    string
		wantErr bool
	}{
		{"internal leg only", []ifaceAddrs{lo,
			{flags: net.FlagUp, addrs: []net.Addr{ipv4("10.89.1.2")}},
		}, "10.89.1.2", false},
		// The egress leg may already be connected by the time the sidecar
		// enumerates; the run-time leg has the lower index and must still win.
		{"egress leg already connected", []ifaceAddrs{lo,
			{flags: net.FlagUp, addrs: []net.Addr{ipv4("10.89.1.2")}},
			{flags: net.FlagUp, addrs: []net.Addr{ipv4("10.88.0.7")}},
		}, "10.89.1.2", false},
		{"down interface skipped", []ifaceAddrs{lo,
			{flags: 0, addrs: []net.Addr{ipv4("10.89.1.2")}},
			{flags: net.FlagUp, addrs: []net.Addr{ipv4("10.88.0.7")}},
		}, "10.88.0.7", false},
		{"ipv6 listed before ipv4 on the same interface", []ifaceAddrs{lo,
			{flags: net.FlagUp, addrs: []net.Addr{ipv6("fd00::2"), ipv4("10.89.1.2")}},
		}, "10.89.1.2", false},
		{"loopback only", []ifaceAddrs{lo}, "", true},
		{"no interfaces", nil, "", true},
		// Falling through to a later interface would bind the egress leg and
		// re-open the listener to the default bridge: fail closed instead.
		{"first candidate ipv6-only fails closed", []ifaceAddrs{lo,
			{flags: net.FlagUp, addrs: []net.Addr{ipv6("fd00::2")}},
			{flags: net.FlagUp, addrs: []net.Addr{ipv4("10.88.0.7")}},
		}, "", true},
	}
	for _, c := range cases {
		got, err := firstIfaceIPv4(c.ifaces)
		if c.wantErr {
			if err == nil {
				t.Errorf("%s: expected an error, got %q", c.name, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: firstIfaceIPv4 = %q, %v, want %q", c.name, got, err, c.want)
		}
	}
}

// TestEgressProxy_ForwardStreamsEventStream proves a forwarded event stream
// reaches the client as it arrives. The upstream withholds its second event
// until the client has read the first, so a proxy that buffers the body
// instead of flushing it times out rather than passing.
func TestEgressProxy_ForwardStreamsEventStream(t *testing.T) {
	firstSeen := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "event: one\ndata: {}\n\n")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-firstSeen:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "event: two\ndata: {}\n\n")
	}))
	defer upstream.Close()
	host, port, _ := net.SplitHostPort(upstream.Listener.Addr().String())

	p := &Proxy{Allow: []string{HostGatewayAlias}, APIPort: port, GatewayDialHost: host, Log: quietLog()}
	proxy := httptest.NewServer(p)
	defer proxy.Close()
	proxyURL, _ := url.Parse(proxy.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(HostGatewayAlias, port)+"/events", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("forward request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("first event did not stream through the proxy: %v", err)
	}
	if line != "event: one\n" {
		t.Fatalf("first line = %q, want %q", line, "event: one\n")
	}
	close(firstSeen)
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read rest of stream: %v", err)
	}
	if !strings.Contains(string(rest), "event: two") {
		t.Fatalf("stream missing second event: %q", rest)
	}
}

func TestStreamingResponse(t *testing.T) {
	for _, tc := range []struct {
		name          string
		contentType   string
		contentLength int64
		want          bool
	}{
		{"event stream", "text/event-stream", -1, true},
		{"event stream with parameters", "text/event-stream; charset=utf-8", 1024, true},
		{"unknown length body", "application/json", -1, true},
		{"known length body", "application/json", 1024, false},
		{"known length without a type", "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{}, ContentLength: tc.contentLength}
			if tc.contentType != "" {
				resp.Header.Set("Content-Type", tc.contentType)
			}
			if got := streamingResponse(resp); got != tc.want {
				t.Errorf("streamingResponse = %v, want %v", got, tc.want)
			}
		})
	}
}

func publicRequest(method, host, port string) *http.Request {
	target := net.JoinHostPort(host, port)
	if method == http.MethodConnect {
		return httptest.NewRequest(method, target, nil)
	}
	return httptest.NewRequest(method, "http://"+target+"/", nil)
}

func TestEgressProxy_PublicModeAdmitsAnyHostName(t *testing.T) {
	// .invalid never resolves, so the request passes the name check and fails
	// at the dial: a 502 instead of the allowlist's 403, with no network use.
	for _, method := range []string{http.MethodConnect, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			allowlist := &Proxy{Allow: []string{"allowed.test"}, Log: quietLog()}
			w := httptest.NewRecorder()
			allowlist.ServeHTTP(w, publicRequest(method, "unlisted.invalid", "443"))
			if w.Code != http.StatusForbidden {
				t.Fatalf("allowlist mode: got %d, want 403", w.Code)
			}

			public := &Proxy{Public: true, Log: quietLog()}
			w = httptest.NewRecorder()
			public.ServeHTTP(w, publicRequest(method, "unlisted.invalid", "443"))
			if w.Code != http.StatusBadGateway {
				t.Fatalf("public mode: got %d: %s, want 502 from the failed dial", w.Code, w.Body)
			}
		})
	}
}

func TestEgressProxy_PublicModeDeniesNonPublicDestinations(t *testing.T) {
	hosts := []string{
		"localhost",       // a name that resolves to loopback
		"127.0.0.1",       // loopback
		"::1",             // IPv6 loopback
		"10.0.0.1",        // private
		"192.168.1.1",     // private
		"169.254.169.254", // link-local cloud metadata
		"100.64.0.1",      // shared address space
		"0.0.0.0",         // unspecified
		"fc00::1",         // unique local
	}
	for _, host := range hosts {
		for _, method := range []string{http.MethodConnect, http.MethodGet} {
			t.Run(host+"/"+method, func(t *testing.T) {
				p := &Proxy{Public: true, Log: quietLog()}
				w := httptest.NewRecorder()
				p.ServeHTTP(w, publicRequest(method, host, "8080"))
				if w.Code != http.StatusForbidden {
					t.Fatalf("got %d: %s, want 403", w.Code, w.Body)
				}
				if !strings.Contains(w.Body.String(), "non-public address") {
					t.Fatalf("body = %q, want the non-public address reason", w.Body)
				}
			})
		}
	}
}

func TestEgressProxy_PublicModeKeepsAPIHostGate(t *testing.T) {
	// With no APIPort or HostPorts the host API stays closed in public mode.
	for _, method := range []string{http.MethodConnect, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			p := &Proxy{Public: true, Log: quietLog()}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, publicRequest(method, HostGatewayAlias, "8080"))
			if w.Code != http.StatusForbidden {
				t.Fatalf("got %d: %s, want 403", w.Code, w.Body)
			}
			if !strings.Contains(w.Body.String(), "no host port configured") {
				t.Fatalf("body = %q, want the host port denial", w.Body)
			}
		})
	}
}

func TestEgressProxy_PublicModeStillRequiresAuth(t *testing.T) {
	p := &Proxy{Public: true, Token: "secret", Log: quietLog()}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, publicRequest(http.MethodConnect, "example.com", "443"))
	if w.Code != http.StatusProxyAuthRequired {
		t.Fatalf("got %d, want 407", w.Code)
	}
}

func fakeInterfaceAddrs(t *testing.T, addrs []net.Addr, err error) {
	t.Helper()
	orig := interfaceAddrs
	interfaceAddrs = func() ([]net.Addr, error) { return addrs, err }
	t.Cleanup(func() { interfaceAddrs = orig })
}

func TestProxyIPControl_PublicModeDeniesLocalInterfaceAddress(t *testing.T) {
	local := &net.IPNet{IP: net.ParseIP("203.0.113.7"), Mask: net.CIDRMask(24, 32)}
	fakeInterfaceAddrs(t, []net.Addr{local}, nil)

	public := (&Proxy{Public: true}).ipControl(false)
	if err := public("tcp", "203.0.113.7:22", nil); err == nil {
		t.Fatal("public mode dialled an address bound to a local interface")
	}
	if err := public("tcp", "8.8.8.8:443", nil); err != nil {
		t.Fatalf("public mode denied a public address on no local interface: %v", err)
	}
	allowlist := (&Proxy{}).ipControl(false)
	if err := allowlist("tcp", "203.0.113.7:22", nil); err != nil {
		t.Fatalf("allowlist mode applies the interface check: %v", err)
	}
}

func TestProxyIPControl_PublicModeFailsClosedWithoutInterfaces(t *testing.T) {
	fakeInterfaceAddrs(t, nil, errors.New("no interfaces"))
	if err := (&Proxy{Public: true}).ipControl(false)("tcp", "8.8.8.8:443", nil); err == nil {
		t.Fatal("public mode dialled while the interface lookup failed")
	}
	var logged strings.Builder
	p := &Proxy{Public: true, Log: slog.New(slog.NewTextHandler(&logged, nil))}
	if err := p.ipControl(false)("tcp", "8.8.8.8:443", nil); err == nil {
		t.Fatal("public mode dialled while the interface lookup failed")
	}
	if !strings.Contains(logged.String(), "no interfaces") {
		t.Fatalf("log = %q, want the lookup error", logged.String())
	}
}

func TestProxyIPControl_DenyPrefixes(t *testing.T) {
	deny := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	for _, public := range []bool{false, true} {
		fakeInterfaceAddrs(t, nil, nil)
		control := (&Proxy{Public: public, Deny: deny}).ipControl(false)
		if err := control("tcp", "203.0.113.9:443", nil); err == nil {
			t.Fatalf("public=%v: dialled an address in Deny", public)
		}
		if err := control("tcp", "8.8.8.8:443", nil); err != nil {
			t.Fatalf("public=%v: denied an address outside Deny: %v", public, err)
		}
	}
	// The API gateway path dials the host on purpose and skips every check.
	if err := (&Proxy{Deny: deny}).ipControl(true)("tcp", "203.0.113.9:8080", nil); err != nil {
		t.Fatalf("API gateway dial denied: %v", err)
	}
}

func TestForwardTargetDefaultsPortByScheme(t *testing.T) {
	for _, tc := range []struct {
		raw, host, port string
		ok              bool
	}{
		{"http://deb.debian.org/debian/", "deb.debian.org", "80", true},
		{"https://deb.debian.org/debian/", "deb.debian.org", "443", true},
		{"HTTP://example.com/", "example.com", "80", true},
		{"http://example.com:8080/", "example.com", "8080", true},
		{"https://example.com:8443/", "example.com", "8443", true},
		{"http://[2001:db8::1]/", "2001:db8::1", "80", true},
		{"ftp://example.com/", "example.com", "", false},
		{"ftp://example.com:21/", "example.com", "", false},
	} {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		host, port, ok := forwardTarget(u)
		if host != tc.host || port != tc.port || ok != tc.ok {
			t.Errorf("forwardTarget(%s) = %q %q %v, want %q %q %v", tc.raw, host, port, ok, tc.host, tc.port, tc.ok)
		}
	}
}

// TestEgressProxy_ForwardPlainHTTPUsesPort80 sends a plain http:// request
// without a port. It must be dialled on port 80, not 443. The transport's dial
// is replaced with one that records the address and connects to a test
// upstream, so the test does not depend on anything listening on port 80.
func TestEgressProxy_ForwardPlainHTTPUsesPort80(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "upstream "+r.URL.Path)
	}))
	defer upstream.Close()

	p := &Proxy{Allow: []string{HostGatewayAlias}, APIPort: "80", GatewayDialHost: "127.0.0.1", Log: quietLog()}
	p.init()
	var dialled []string
	p.transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialled = append(dialled, addr)
		var d net.Dialer
		return d.DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	r := httptest.NewRequest(http.MethodGet, "http://"+HostGatewayAlias+"/api/ping", nil)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Body.String() != "upstream /api/ping" {
		t.Fatalf("got %d %q, want the upstream response", w.Code, w.Body)
	}
	if !slices.Equal(dialled, []string{"127.0.0.1:80"}) {
		t.Errorf("dialled %v, want [127.0.0.1:80]", dialled)
	}
}

func TestEgressProxy_ForwardRejectsUnsupportedScheme(t *testing.T) {
	for _, target := range []string{"ftp://example.com/file", "ftp://example.com:21/file"} {
		p := &Proxy{Public: true, Log: quietLog()}
		r := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d: %s, want 400", target, w.Code, w.Body)
		}
	}
}
