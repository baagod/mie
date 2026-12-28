package mie

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestCompileProxyRulesPanic(t *testing.T) {
	cases := []struct {
		name  string
		rules []ProxyRule
	}{
		{
			name:  "空 Header",
			rules: []ProxyRule{{Header: "   ", Proxies: []string{"127.0.0.1"}}},
		},
		{
			name:  "头名带空格",
			rules: []ProxyRule{{Header: "X-Real IP", Proxies: []string{"127.0.0.1"}}},
		},
		{
			name:  "头名尾随冒号",
			rules: []ProxyRule{{Header: "X-Real-IP:", Proxies: []string{"127.0.0.1"}}},
		},
		{
			name:  "空 Proxies",
			rules: []ProxyRule{{Header: "X-Real-IP", Proxies: nil}},
		},
		{
			name:  "非法 IP",
			rules: []ProxyRule{{Header: "X-Real-IP", Proxies: []string{"not-an-ip"}}},
		},
		{
			name:  "非法 CIDR",
			rules: []ProxyRule{{Header: "X-Real-IP", Proxies: []string{"10.0.0.0/33"}}},
		},
		{
			name:  "带 zone 的 IP",
			rules: []ProxyRule{{Header: "X-Real-IP", Proxies: []string{"fe80::1%eth0"}}},
		},
		{
			name:  "非法 IPv4-mapped CIDR 掩码",
			rules: []ProxyRule{{Header: "X-Real-IP", Proxies: []string{"::ffff:10.0.0.0/64"}}},
		},
		{
			name:  "禁止通配符糖",
			rules: []ProxyRule{{Header: "X-Real-IP", Proxies: []string{"*"}}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mustPanicWith(t, "", func() { _ = compileProxyRules(tc.rules) })
		})
	}
}

func TestResolveIP(t *testing.T) {
	xff10 := []ProxyRule{{Header: "X-Forwarded-For", Proxies: []string{"10.0.0.0/8"}}}
	realLocal := []ProxyRule{{Header: "X-Real-IP", Proxies: []string{"127.0.0.1"}}}
	dualStack := []ProxyRule{{Header: "X-Forwarded-For", Proxies: []string{"127.0.0.1", "::ffff:10.0.0.0/104"}}}
	multiRules := []ProxyRule{
		{Header: "CF-Connecting-IP", Proxies: []string{"127.0.0.1"}},
		{Header: "X-Real-IP", Proxies: []string{"127.0.0.1"}},
	}

	for _, tc := range []struct {
		name    string
		rules   []ProxyRule
		remote  string
		headers [][2]string
		want    string
	}{
		{"零配置忽略一切代理头", nil, "198.51.100.10:54321", [][2]string{{"X-Forwarded-For", "1.2.3.4"}, {"X-Real-IP", "5.6.7.8"}}, "198.51.100.10"},
		{"小写头名照样命中", []ProxyRule{{Header: "x-real-ip", Proxies: []string{"127.0.0.1"}}}, "127.0.0.1:1234", [][2]string{{"x-real-ip", "198.51.100.7"}}, "198.51.100.7"},
		{"非可信直连对端伪造单值头被拒绝_防Echo_CVE-2026-118265", []ProxyRule{{Header: "X-Real-IP", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}}}, "203.0.113.99:40000", [][2]string{{"X-Real-IP", "127.0.0.1"}}, "203.0.113.99"},
		{"XFF左侧伪造IP被忽略_防Chi_CVE-2026-72815", xff10, "10.0.0.1:1234", [][2]string{{"X-Forwarded-For", "8.8.8.8, 203.0.113.9, 10.0.0.2"}}, "203.0.113.9"},
		{"XFF多行同名头从最后一行倒扫_防HeaderGet绕过", []ProxyRule{{Header: "x-forwarded-for", Proxies: []string{"10.0.0.0/8"}}}, "10.0.0.1:1234", [][2]string{{"X-Forwarded-For", "8.8.8.8"}, {"X-Forwarded-For", "203.0.113.9, 10.0.0.2"}}, "203.0.113.9"},
		{"XFF全链均为可信代理时返回最左合法IP", xff10, "10.0.0.1:1234", [][2]string{{"X-Forwarded-For", "10.0.0.5"}, {"X-Forwarded-For", "10.0.0.2"}}, "10.0.0.5"},
		{"XFF中途遇到非法项立即停止并回退peer", xff10, "10.0.0.1:1234", [][2]string{{"X-Forwarded-For", "8.8.8.8, garbage, 10.0.0.2"}}, "10.0.0.1"},
		{"单值头多行严格拒绝并回退peer", realLocal, "127.0.0.1:1234", [][2]string{{"X-Real-IP", "8.8.8.8"}, {"X-Real-IP", "203.0.113.9"}}, "127.0.0.1"},
		{"单值头逗号严格拒绝并回退peer", realLocal, "127.0.0.1:1234", [][2]string{{"X-Real-IP", "8.8.8.8, 203.0.113.9"}}, "127.0.0.1"},
		{"双栈IPv4_mapped_IPv6带端口", dualStack, "[::ffff:127.0.0.1]:50000", [][2]string{{"X-Forwarded-For", "203.0.113.9:54321, 10.0.0.2"}}, "203.0.113.9"},
		{"双栈IPv4_mapped_IPv6带zone回退peer", dualStack, "[::ffff:127.0.0.1]:50000", [][2]string{{"X-Forwarded-For", "fe80::1%eth0"}}, "127.0.0.1"},
		{"多规则缺失继续下一条", multiRules, "127.0.0.1:9999", [][2]string{{"X-Real-IP", "198.51.100.7"}}, "198.51.100.7"},
		{"多规则非法直接回退peer", multiRules, "127.0.0.1:9999", [][2]string{{"CF-Connecting-IP", "not-an-ip"}, {"X-Real-IP", "198.51.100.7"}}, "127.0.0.1"},
		{"显式全网段0.0.0.0/0与::/0适配无固定网关云平台", []ProxyRule{{Header: "Fly-Client-IP", Proxies: []string{"0.0.0.0/0", "::/0"}}}, "[2a09:8280:1::1]:443", [][2]string{{"Fly-Client-IP", "203.0.113.42"}}, "203.0.113.42"},
		{"Unix_Socket等非IP_RemoteAddr原样回退", realLocal, "@", [][2]string{{"X-Real-IP", "1.2.3.4"}}, "@"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tc.remote
			for _, kv := range tc.headers {
				r.Header.Add(kv[0], kv[1])
			}
			if got := resolveIP(r, compileProxyRules(tc.rules)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAppIPIntegration(t *testing.T) {
	newIPApp := func(rules ...ProxyRule) *App {
		a := New(Config{TrustedProxies: rules})
		a.Get("/ip", func(c *Ctx, _ struct{}) string { return c.IP() })
		return a
	}
	app := newIPApp(
		ProxyRule{Header: "CF-Connecting-IP", Proxies: []string{"173.245.48.0/20"}},
		ProxyRule{Header: "X-Forwarded-For", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
	)
	appFwd := newIPApp(ProxyRule{Header: "forwarded", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}})

	for _, tc := range []struct {
		name    string
		app     *App
		remote  string
		headers [][2]string
		want    string
	}{
		{"xff", app, "127.0.0.1:54321", [][2]string{{"X-Forwarded-For", "8.8.8.8, 203.0.113.55, 10.0.0.2"}}, "203.0.113.55"},
		{"cf", app, "173.245.48.10:443", [][2]string{{"CF-Connecting-IP", "198.51.100.22"}}, "198.51.100.22"},
		{"direct spoof", app, "203.0.113.99:12345", [][2]string{{"CF-Connecting-IP", "1.1.1.1"}, {"X-Forwarded-For", "127.0.0.1"}}, "203.0.113.99"},
		{"forwarded", appFwd, "127.0.0.1:54321", [][2]string{{"Forwarded", `for="1.1.1.1, for="[2001:db8:cafe::17]:_p1";proto=https, for=10.0.0.2`}}, "2001:db8:cafe::17"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/ip", nil)
		req.RemoteAddr = tc.remote
		for _, kv := range tc.headers {
			req.Header.Add(kv[0], kv[1])
		}
		rec := httptest.NewRecorder()
		tc.app.ServeHTTP(rec, req)
		if rec.Body.String() != tc.want {
			t.Fatalf("%s integration: got %q, want %q", tc.name, rec.Body.String(), tc.want)
		}
	}
}

func BenchmarkIP(b *testing.B) {
	proxies := []string{"127.0.0.1", "10.0.0.0/8"}
	for _, bc := range []struct {
		name   string
		header string
		remote string
		val    string
	}{
		{"NoProxy", "", "203.0.113.9:54321", ""},
		{"SingleHeader_XRealIP", "X-Real-IP", "127.0.0.1:54321", "203.0.113.9"},
		{"XFF_3Hops", "X-Forwarded-For", "10.0.0.1:54321", "8.8.8.8, 203.0.113.9, 10.0.0.2"},
		{"Forwarded_3Hops", HeaderForwarded, "10.0.0.1:54321", `for=8.8.8.8, for="203.0.113.9:4711";proto=https, for=10.0.0.2`},
	} {
		b.Run(bc.name, func(b *testing.B) {
			var raw []ProxyRule
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = bc.remote
			if bc.header != "" {
				raw = []ProxyRule{{Header: bc.header, Proxies: proxies}}
				r.Header.Set(bc.header, bc.val)
			}
			rules := compileProxyRules(raw)
			b.ReportAllocs()
			for b.Loop() {
				_ = resolveIP(r, rules)
			}
		})
	}
}

func TestCompileProxyRulesDoesNotMutateInput(t *testing.T) {
	shared := []ProxyRule{{Header: "x-real-ip", Proxies: []string{"127.0.0.1"}}}
	done := make(chan struct{}, 2)
	for range 2 {
		go func() {
			_ = New(Config{TrustedProxies: shared})
			done <- struct{}{}
		}()
	}
	<-done
	<-done
	if shared[0].Header != "x-real-ip" || shared[0].prefixes != nil {
		t.Fatalf("input slice was mutated: %+v", shared[0])
	}
}

func TestResolveIPForwarded(t *testing.T) {
	rules := compileProxyRules([]ProxyRule{
		{Header: HeaderForwarded, Proxies: []string{"10.0.0.0/8"}},
	})

	cases := []struct {
		name    string
		headers []string
		want    string
	}{
		{
			name:    "single ipv4",
			headers: []string{`for=203.0.113.9`},
			want:    "203.0.113.9",
		},
		{
			name:    "quoted ipv4 with port and mixed case params",
			headers: []string{`by=10.0.0.1;FOR="203.0.113.9:4711";proto=https;host=example.com`},
			want:    "203.0.113.9",
		},
		{
			name:    "quoted ipv4 without port",
			headers: []string{`for="203.0.113.9"`},
			want:    "203.0.113.9",
		},
		{
			name:    "bracketed ipv6 without port",
			headers: []string{`for="[2001:db8:cafe::17]"`},
			want:    "2001:db8:cafe::17",
		},
		{
			name:    "bracketed ipv6 with port",
			headers: []string{`for="[2001:db8:cafe::17]:4711"`},
			want:    "2001:db8:cafe::17",
		},
		{
			name:    "ipv4 mapped ipv6 unmapped",
			headers: []string{`for="[::ffff:203.0.113.9]:443"`},
			want:    "203.0.113.9",
		},
		{
			name:    "ipv4 mapped ipv6 without port unmapped",
			headers: []string{`for="[::ffff:203.0.113.9]"`},
			want:    "203.0.113.9",
		},
		{
			name:    "multi-hop and multi-line",
			headers: []string{`for=8.8.8.8, for=203.0.113.9`, `for=10.0.0.2`},
			want:    "203.0.113.9",
		},
		{
			name:    "all trusted chain returns leftmost",
			headers: []string{`for=10.0.0.5, for=10.0.0.2`},
			want:    "10.0.0.5",
		},
		{
			name:    "forwarded header sabotage left unclosed quote",
			headers: []string{`for="1.1.1.1, for=203.0.113.9, for=10.0.0.2`},
			want:    "203.0.113.9",
		},
		{
			name:    "quoted comma and semicolon in extension param",
			headers: []string{`for=203.0.113.9;ext="a,b;c", for=10.0.0.2`},
			want:    "203.0.113.9",
		},
		{
			name:    "even backslashes close quote",
			headers: []string{`for=203.0.113.9;ext="a\\";proto=https`},
			want:    "203.0.113.9",
		},
		{
			name:    "odd backslashes keep quote open",
			headers: []string{`for=203.0.113.9;ext="a\",b;c"`},
			want:    "203.0.113.9",
		},
		{
			name:    "trailing semicolon allowed",
			headers: []string{`for=203.0.113.9;`},
			want:    "203.0.113.9",
		},
		{
			name:    "rightmost unclosed quote fail-closed",
			headers: []string{`for=203.0.113.9;ext="unclosed`},
			want:    "10.0.0.1",
		},
		{
			name:    "duplicate for param fail-closed",
			headers: []string{`for=1.1.1.1;for=2.2.2.2`},
			want:    "10.0.0.1",
		},
		{
			name:    "missing for param fail-closed",
			headers: []string{`proto=https;host=example.com`},
			want:    "10.0.0.1",
		},
		{
			name:    "malformed param without equals fail-closed",
			headers: []string{`for=203.0.113.9;garbage`},
			want:    "10.0.0.1",
		},
		{
			name:    "unknown hop fail-closed",
			headers: []string{`for=1.1.1.1, for=unknown, for=10.0.0.2`},
			want:    "10.0.0.1",
		},
		{
			name:    "obfuscated identifier fail-closed",
			headers: []string{`for=_hidden`},
			want:    "10.0.0.1",
		},
		{
			name:    "trailing empty element fail-closed",
			headers: []string{`for=203.0.113.9, `},
			want:    "10.0.0.1",
		},
		{
			name:    "bracketed ipv4 rejected",
			headers: []string{`for="[1.2.3.4]"`},
			want:    "10.0.0.1",
		},
		{
			name:    "bare quoted ipv6 rejected",
			headers: []string{`for="2001:db8::1"`},
			want:    "10.0.0.1",
		},
		{
			name:    "bare quoted ipv4-mapped ipv6 rejected",
			headers: []string{`for="::ffff:203.0.113.9"`},
			want:    "10.0.0.1",
		},
		{
			name:    "unquoted ipv6 rejected",
			headers: []string{`for=2001:db8::1`},
			want:    "10.0.0.1",
		},
		{
			name:    "unquoted ipv4 with port rejected",
			headers: []string{`for=203.0.113.9:4711`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 with zone rejected",
			headers: []string{`for="[fe80::1%eth0]"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 with zone and port rejected",
			headers: []string{`for="[fe80::1%eth0]:443"`},
			want:    "10.0.0.1",
		},
		{
			name:    "quoted backslash in ip rejected",
			headers: []string{`for="\203.0.113.9"`},
			want:    "10.0.0.1",
		},
		{
			name:    "quoted whitespace in ip rejected",
			headers: []string{`for=" 203.0.113.9 "`},
			want:    "10.0.0.1",
		},
		{
			name:    "single quote in for value rejected",
			headers: []string{`for="`},
			want:    "10.0.0.1",
		},
		{
			name:    "trailing junk after closing quote rejected",
			headers: []string{`for="203.0.113.9"junk`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv4 with obfuscated port",
			headers: []string{`for="203.0.113.9:_p1-a.b_2"`},
			want:    "203.0.113.9",
		},
		{
			name:    "ipv6 with obfuscated port",
			headers: []string{`for="[2001:db8:cafe::17]:_secret"`},
			want:    "2001:db8:cafe::17",
		},
		{
			name:    "ipv4 mapped ipv6 with obfuscated port",
			headers: []string{`for="[::ffff:203.0.113.9]:_p"`},
			want:    "203.0.113.9",
		},
		{
			name:    "ipv4 with bare underscore obfport rejected",
			headers: []string{`for="203.0.113.9:_"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv4 with invalid obfport char rejected",
			headers: []string{`for="203.0.113.9:_bad!"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 with invalid obfport char rejected",
			headers: []string{`for="[2001:db8::1]:_bad!"`},
			want:    "10.0.0.1",
		},
		{
			name:    "bracketed ipv4 with obfport rejected",
			headers: []string{`for="[203.0.113.9]:_p"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 with zone and obfport rejected",
			headers: []string{`for="[fe80::1%eth0]:_p"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 with junk after bracket rejected",
			headers: []string{`for="[2001:db8::1]junk"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 missing closing bracket rejected",
			headers: []string{`for="[2001:db8::1"`},
			want:    "10.0.0.1",
		},
		{
			name:    "bracketed ipv4 with port rejected",
			headers: []string{`for="[1.2.3.4]:80"`},
			want:    "10.0.0.1",
		},
		{
			name:    "unclosed quote left of for in same element fail-closed",
			headers: []string{`ext="unclosed;for=203.0.113.9`},
			want:    "10.0.0.1",
		},
		{
			name:    "space around equals in sibling param rejected",
			headers: []string{`for = 1.1.1.1; for=203.0.113.9`},
			want:    "10.0.0.1",
		},
		{
			name:    "space before equals rejected",
			headers: []string{`for =203.0.113.9`},
			want:    "10.0.0.1",
		},
		{
			name:    "space after equals rejected",
			headers: []string{`for= 203.0.113.9`},
			want:    "10.0.0.1",
		},
		{
			name:    "empty header value fail-closed",
			headers: []string{``},
			want:    "10.0.0.1",
		},
		{
			name:    "trailing empty header line fail-closed",
			headers: []string{`for=203.0.113.9`, ``},
			want:    "10.0.0.1",
		},
		{
			name:    "empty quoted for value rejected",
			headers: []string{`for=""`},
			want:    "10.0.0.1",
		},
		{
			name:    "empty sibling value rejected",
			headers: []string{`for=203.0.113.9;proto=`},
			want:    "10.0.0.1",
		},
		{
			name:    "empty sibling name rejected",
			headers: []string{`for=203.0.113.9;=https`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv4 empty port rejected",
			headers: []string{`for="203.0.113.9:"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv4 port overflow rejected",
			headers: []string{`for="203.0.113.9:65536"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 empty port rejected",
			headers: []string{`for="[2001:db8::1]:"`},
			want:    "10.0.0.1",
		},
		{
			name:    "ipv6 port overflow rejected",
			headers: []string{`for="[2001:db8::1]:65536"`},
			want:    "10.0.0.1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = "10.0.0.1:54321"
			for _, h := range tc.headers {
				r.Header.Add(HeaderForwarded, h)
			}
			if got := resolveIP(r, rules); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	// Invalid Forwarded must fail closed and never fall through to later ProxyRules.
	t.Run("invalid forwarded does not fall through", func(t *testing.T) {
		multi := compileProxyRules([]ProxyRule{
			{Header: HeaderForwarded, Proxies: []string{"10.0.0.0/8"}},
			{Header: HeaderXRealIP, Proxies: []string{"10.0.0.0/8"}},
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "10.0.0.1:54321"
		r.Header.Set(HeaderForwarded, `for=unknown`)
		r.Header.Set(HeaderXRealIP, "203.0.113.9")
		if got := resolveIP(r, multi); got != "10.0.0.1" {
			t.Fatalf("got %q, want 10.0.0.1", got)
		}
	})
}

func TestParseForwardedForValueTruncatedQuote(t *testing.T) {
	for _, in := range []string{"", `"`} {
		if _, ok := parseForwardedForValue(in); ok {
			t.Fatalf("parseForwardedForValue(%q) unexpectedly accepted", in)
		}
	}
}

func TestExtractForwardedZeroAlloc(t *testing.T) {
	rules := compileProxyRules([]ProxyRule{
		{Header: HeaderForwarded, Proxies: []string{"10.0.0.0/8"}},
	})
	vals := []string{`for=8.8.8.8, for="203.0.113.9:4711";proto=https;ext="a,b;c", for=10.0.0.2`}
	parseAllocs := testing.AllocsPerRun(100, func() {
		ip, ok := extractForwarded(vals, &rules[0])
		if !ok || !ip.IsValid() {
			t.Fatal("unexpected parse failure")
		}
	})
	if parseAllocs != 0 {
		t.Fatalf("extractForwarded allocs = %.1f, want 0", parseAllocs)
	}
}

func fuzzProxyRule() *ProxyRule {
	return &ProxyRule{
		prefixes: []netip.Prefix{
			netip.MustParsePrefix("10.0.0.0/8"),
			netip.MustParsePrefix("127.0.0.0/8"),
			netip.MustParsePrefix("::1/128"),
		},
	}
}

func assertValidClientIP(t *testing.T, input string, ip netip.Addr) {
	t.Helper()
	if !ip.IsValid() {
		t.Fatalf("input %q returned invalid Addr", input)
	}
	if ip.Zone() != "" {
		t.Fatalf("input %q returned Addr with zone: %v", input, ip)
	}
	if ip.Is4In6() {
		t.Fatalf("input %q returned unmapped IPv4-mapped IPv6: %v", input, ip)
	}
}

func FuzzExtractXFF(f *testing.F) {
	f.Add("203.0.113.1")
	f.Add("10.0.0.1, 10.0.0.2")
	f.Add("203.0.113.1, 10.0.0.1")
	f.Add("spoof, 203.0.113.1, 10.0.0.1")
	f.Add("[2001:db8::1]:443, ::1")
	f.Add("::ffff:203.0.113.9, 10.0.0.2")
	f.Add("fe80::1%eth0, 10.0.0.1")
	f.Add(", 10.0.0.1")
	f.Add("")

	rule := fuzzProxyRule()
	trustedProxy := netip.MustParseAddr("127.0.0.1")
	f.Fuzz(func(t *testing.T, raw string) {
		if ip, ok := extractXFF([]string{raw}, rule); ok {
			assertValidClientIP(t, raw, ip)
			if rule.trusts(ip) {
				// 全可信链必须取最左：左侧再拼一个可信代理，结果就是该代理。
				if got, ok := extractXFF([]string{"127.0.0.1", raw}, rule); !ok || got != trustedProxy {
					t.Fatalf("prepending trusted proxy to all-trusted XFF(%q) = (%v, %v), want (%v, true)", raw, got, ok, trustedProxy)
				}
			} else {
				// 非全可信结果必须是最右不可信：左侧再拼伪造外网头不得改变结果。
				if got, ok := extractXFF([]string{"198.51.100.1", raw}, rule); !ok || got != ip {
					t.Fatalf("prepending spoofed XFF(%q) = (%v, %v), want (%v, true)", raw, got, ok, ip)
				}
				ip2, ok2 := extractXFF([]string{raw, "10.0.0.1"}, rule)
				if !ok2 || ip2 != ip {
					t.Fatalf("appending trusted proxy changed XFF(%q): got (%v, %v), want (%v, true)", raw, ip2, ok2, ip)
				}
			}
			if got, ok := extractXFF([]string{raw, "garbage, 10.0.0.1"}, rule); ok {
				t.Fatalf("XFF(%q) skipped invalid middle segment: got %v", raw, got)
			}
			if got, ok := extractXFF([]string{raw + ", garbage"}, rule); ok {
				t.Fatalf("XFF(%q) skipped trailing invalid segment: got %v", raw, got)
			}
		} else if ip2, ok2 := extractXFF([]string{"198.51.100.1", raw}, rule); ok2 {
			t.Fatalf("invalid XFF(%q) skipped to spoofed left header: %v", raw, ip2)
		}
	})
}

func FuzzExtractForwarded(f *testing.F) {
	f.Add("for=203.0.113.1")
	f.Add("for=10.0.0.1, for=10.0.0.2")
	f.Add(`for="203.0.113.1:8080", for=10.0.0.1`)
	f.Add(`for="[2001:db8::1]:443";proto=https, for=::1`)
	f.Add(`for="[2001:db8::1]:443";proto=https, for="[::1]"`)
	f.Add(`for="[::ffff:203.0.113.9]"`)
	f.Add(`for=unknown`)
	f.Add(`for=_hidden`)
	f.Add(`for="203.0.113.1;proto=https`)
	f.Add(`for=203.0.113.1;for=198.51.100.1`)
	f.Add(`by=10.0.0.1;msg="for=198.51.100.1";for=203.0.113.1`)
	f.Add(`for="[fe80::1%eth0]"`)
	f.Add(`for="203.0.113.1:_secret"`)
	f.Add(`for=203.0.113.1, bad, for=10.0.0.1`)
	f.Add("")

	rule := fuzzProxyRule()
	trustedProxy := netip.MustParseAddr("127.0.0.1")
	f.Fuzz(func(t *testing.T, raw string) {
		if ip, ok := extractForwarded([]string{raw}, rule); ok {
			assertValidClientIP(t, raw, ip)
			// 无逗号且无转义反斜杠时，未闭合引号必须拒绝成功。
			singleElement := !strings.Contains(raw, ",")
			if singleElement && !strings.Contains(raw, `\`) && strings.Count(raw, `"`)%2 != 0 {
				t.Fatalf("unclosed quote passed extractForwarded(%q) -> %v", raw, ip)
			}
			if rule.trusts(ip) {
				// 全可信链必须取最左：左侧再拼一个可信代理，结果就是该代理。
				if got, ok := extractForwarded([]string{"for=127.0.0.1", raw}, rule); !ok || got != trustedProxy {
					t.Fatalf("prepending trusted proxy to all-trusted Forwarded(%q) = (%v, %v), want (%v, true)", raw, got, ok, trustedProxy)
				}
			} else {
				// 非全可信结果必须是最右不可信：左侧再拼伪造外网头不得改变结果。
				if got, ok := extractForwarded([]string{"for=198.51.100.1", raw}, rule); !ok || got != ip {
					t.Fatalf("prepending spoofed Forwarded(%q) = (%v, %v), want (%v, true)", raw, got, ok, ip)
				}
				ip2, ok2 := extractForwarded([]string{raw, "for=10.0.0.1"}, rule)
				if !ok2 || ip2 != ip {
					t.Fatalf("appending trusted proxy changed Forwarded(%q): got (%v, %v), want (%v, true)", raw, ip2, ok2, ip)
				}
			}
			if got, ok := extractForwarded([]string{raw, "for=unknown, for=10.0.0.1"}, rule); ok {
				t.Fatalf("Forwarded(%q) skipped invalid middle segment: got %v", raw, got)
			}
			if got, ok := extractForwarded([]string{raw + ", for=unknown"}, rule); ok {
				t.Fatalf("Forwarded(%q) skipped trailing invalid segment: got %v", raw, got)
			}
		} else if ip2, ok2 := extractForwarded([]string{"for=198.51.100.1", raw}, rule); ok2 {
			t.Fatalf("invalid Forwarded(%q) skipped to spoofed left header: %v", raw, ip2)
		}
	})
}
