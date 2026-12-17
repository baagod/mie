package mie

import (
	"net/http"
	"net/http/httptest"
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
			defer func() {
				if recover() == nil {
					t.Fatalf("expected panic for %s", tc.name)
				}
			}()
			_ = compileProxyRules(tc.rules)
		})
	}
}

func TestResolveIP(t *testing.T) {
	makeReq := func(remoteAddr string, headers [][2]string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remoteAddr
		for _, kv := range headers {
			r.Header.Add(kv[0], kv[1])
		}
		return r
	}

	t.Run("零配置忽略一切代理头", func(t *testing.T) {
		r := makeReq("198.51.100.10:54321", [][2]string{
			{"X-Forwarded-For", "1.2.3.4"},
			{"X-Real-IP", "5.6.7.8"},
		})
		if got := resolveIP(r, nil); got != "198.51.100.10" {
			t.Fatalf("got %q, want 198.51.100.10", got)
		}
	})

	t.Run("小写头名照样命中", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "x-real-ip", Proxies: []string{"127.0.0.1"}},
		})
		r := makeReq("127.0.0.1:1234", [][2]string{
			{"x-real-ip", "198.51.100.7"},
		})
		if got := resolveIP(r, rules); got != "198.51.100.7" {
			t.Fatalf("got %q, want 198.51.100.7", got)
		}
	})

	t.Run("非可信直连对端伪造单值头被拒绝_防Echo_CVE-2026-118265", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Real-IP", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
		})
		// 攻击者直连公网 IP，并在 X-Real-IP 里塞入可信内网地址 127.0.0.1
		r := makeReq("203.0.113.99:40000", [][2]string{
			{"X-Real-IP", "127.0.0.1"},
		})
		if got := resolveIP(r, rules); got != "203.0.113.99" {
			t.Fatalf("got %q, want 203.0.113.99", got)
		}
	})

	t.Run("XFF左侧伪造IP被忽略_防Chi_CVE-2026-72815", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Forwarded-For", Proxies: []string{"10.0.0.0/8"}},
		})
		// 攻击者自带 8.8.8.8，经过边缘代理与内网代理追加
		r := makeReq("10.0.0.1:1234", [][2]string{
			{"X-Forwarded-For", "8.8.8.8, 203.0.113.9, 10.0.0.2"},
		})
		if got := resolveIP(r, rules); got != "203.0.113.9" {
			t.Fatalf("got %q, want 203.0.113.9", got)
		}
	})

	t.Run("XFF多行同名头从最后一行倒扫_防HeaderGet绕过", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "x-forwarded-for", Proxies: []string{"10.0.0.0/8"}},
		})
		r := makeReq("10.0.0.1:1234", [][2]string{
			{"X-Forwarded-For", "8.8.8.8"},
			{"X-Forwarded-For", "203.0.113.9, 10.0.0.2"},
		})
		if got := resolveIP(r, rules); got != "203.0.113.9" {
			t.Fatalf("got %q, want 203.0.113.9", got)
		}
	})

	t.Run("XFF全链均为可信代理时返回最左合法IP", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Forwarded-For", Proxies: []string{"10.0.0.0/8"}},
		})
		r := makeReq("10.0.0.1:1234", [][2]string{
			{"X-Forwarded-For", "10.0.0.5"},
			{"X-Forwarded-For", "10.0.0.2"},
		})
		if got := resolveIP(r, rules); got != "10.0.0.5" {
			t.Fatalf("got %q, want 10.0.0.5", got)
		}
	})

	t.Run("XFF中途遇到非法项立即停止并回退peer", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Forwarded-For", Proxies: []string{"10.0.0.0/8"}},
		})
		r := makeReq("10.0.0.1:1234", [][2]string{
			{"X-Forwarded-For", "8.8.8.8, garbage, 10.0.0.2"},
		})
		if got := resolveIP(r, rules); got != "10.0.0.1" {
			t.Fatalf("got %q, want 10.0.0.1", got)
		}
	})

	t.Run("单值头出现多行或逗号时严格拒绝并回退peer", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Real-IP", Proxies: []string{"127.0.0.1"}},
		})

		rMultiLine := makeReq("127.0.0.1:1234", [][2]string{
			{"X-Real-IP", "8.8.8.8"},
			{"X-Real-IP", "203.0.113.9"},
		})
		if got := resolveIP(rMultiLine, rules); got != "127.0.0.1" {
			t.Fatalf("multi-line: got %q, want 127.0.0.1", got)
		}

		rComma := makeReq("127.0.0.1:1234", [][2]string{
			{"X-Real-IP", "8.8.8.8, 203.0.113.9"},
		})
		if got := resolveIP(rComma, rules); got != "127.0.0.1" {
			t.Fatalf("comma: got %q, want 127.0.0.1", got)
		}
	})

	t.Run("双栈IPv4_mapped_IPv6与带端口值及zone校验", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Forwarded-For", Proxies: []string{"127.0.0.1", "::ffff:10.0.0.0/104"}},
		})

		// 直连对端是 ::ffff:127.0.0.1，XFF 里带客户端端口
		rPort := makeReq("[::ffff:127.0.0.1]:50000", [][2]string{
			{"X-Forwarded-For", "203.0.113.9:54321, 10.0.0.2"},
		})
		if got := resolveIP(rPort, rules); got != "203.0.113.9" {
			t.Fatalf("mapped+port: got %q, want 203.0.113.9", got)
		}

		// 头中带网卡 zone 必须判非法并回退 peer
		rZone := makeReq("[::ffff:127.0.0.1]:50000", [][2]string{
			{"X-Forwarded-For", "fe80::1%eth0"},
		})
		if got := resolveIP(rZone, rules); got != "127.0.0.1" {
			t.Fatalf("zone: got %q, want 127.0.0.1", got)
		}
	})

	t.Run("多规则顺序匹配_缺失继续下一条_非法直接回退peer", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "CF-Connecting-IP", Proxies: []string{"127.0.0.1"}},
			{Header: "X-Real-IP", Proxies: []string{"127.0.0.1"}},
		})

		// 第一条头缺失 -> 继续匹配第二条 X-Real-IP
		rFallback := makeReq("127.0.0.1:9999", [][2]string{
			{"X-Real-IP", "198.51.100.7"},
		})
		if got := resolveIP(rFallback, rules); got != "198.51.100.7" {
			t.Fatalf("fallback: got %q, want 198.51.100.7", got)
		}

		// 第一条头存在但非法 -> 直接回退 peer，不再往下猜 X-Real-IP
		rInvalid := makeReq("127.0.0.1:9999", [][2]string{
			{"CF-Connecting-IP", "not-an-ip"},
			{"X-Real-IP", "198.51.100.7"},
		})
		if got := resolveIP(rInvalid, rules); got != "127.0.0.1" {
			t.Fatalf("invalid: got %q, want 127.0.0.1", got)
		}
	})

	t.Run("显式全网段0.0.0.0/0与::/0适配无固定网关云平台", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "Fly-Client-IP", Proxies: []string{"0.0.0.0/0", "::/0"}},
		})
		r := makeReq("[2a09:8280:1::1]:443", [][2]string{
			{"Fly-Client-IP", "203.0.113.42"},
		})
		if got := resolveIP(r, rules); got != "203.0.113.42" {
			t.Fatalf("got %q, want 203.0.113.42", got)
		}
	})

	t.Run("Unix_Socket等非IP_RemoteAddr原样回退", func(t *testing.T) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Real-IP", Proxies: []string{"127.0.0.1"}},
		})
		r := makeReq("@", [][2]string{
			{"X-Real-IP", "1.2.3.4"},
		})
		if got := resolveIP(r, rules); got != "@" {
			t.Fatalf("got %q, want @", got)
		}
	})
}

func TestAppIPIntegration(t *testing.T) {
	app := New(Config{
		TrustedProxies: []ProxyRule{
			{Header: "CF-Connecting-IP", Proxies: []string{"173.245.48.0/20"}},
			{Header: "X-Forwarded-For", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
		},
	})
	app.Get("/ip", func(c *Ctx, _ struct{}) string {
		return c.IP()
	})

	// 1. 经内网代理 + 伪造左值
	req := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Add("X-Forwarded-For", "8.8.8.8, 203.0.113.55, 10.0.0.2")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Body.String() != "203.0.113.55" {
		t.Fatalf("xff integration: got %q, want 203.0.113.55", rec.Body.String())
	}

	// 2. 经 Cloudflare 网段
	req2 := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req2.RemoteAddr = "173.245.48.10:443"
	req2.Header.Set("CF-Connecting-IP", "198.51.100.22")
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	if rec2.Body.String() != "198.51.100.22" {
		t.Fatalf("cf integration: got %q, want 198.51.100.22", rec2.Body.String())
	}

	// 3. 公网直连伪造两个头，全部忽略
	req3 := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req3.RemoteAddr = "203.0.113.99:12345"
	req3.Header.Set("CF-Connecting-IP", "1.1.1.1")
	req3.Header.Set("X-Forwarded-For", "127.0.0.1")
	rec3 := httptest.NewRecorder()
	app.ServeHTTP(rec3, req3)
	if rec3.Body.String() != "203.0.113.99" {
		t.Fatalf("direct spoof integration: got %q, want 203.0.113.99", rec3.Body.String())
	}

	// 4. 小写 "forwarded" 规则经 compileProxyRules 规范化后端到端命中 RFC 7239 解析
	appFwd := New(Config{
		TrustedProxies: []ProxyRule{
			{Header: "forwarded", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
		},
	})
	appFwd.Get("/ip", func(c *Ctx, _ struct{}) string {
		return c.IP()
	})
	req4 := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req4.RemoteAddr = "127.0.0.1:54321"
	req4.Header.Set("Forwarded", `for="1.1.1.1, for="[2001:db8:cafe::17]:_p1";proto=https, for=10.0.0.2`)
	rec4 := httptest.NewRecorder()
	appFwd.ServeHTTP(rec4, req4)
	if rec4.Body.String() != "2001:db8:cafe::17" {
		t.Fatalf("forwarded integration: got %q, want 2001:db8:cafe::17", rec4.Body.String())
	}
}

func BenchmarkIP(b *testing.B) {
	b.Run("NoProxy", func(b *testing.B) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "203.0.113.9:54321"
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = resolveIP(r, nil)
		}
	})

	b.Run("SingleHeader_XRealIP", func(b *testing.B) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Real-IP", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "127.0.0.1:54321"
		r.Header.Set("X-Real-IP", "203.0.113.9")
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = resolveIP(r, rules)
		}
	})

	b.Run("XFF_3Hops", func(b *testing.B) {
		rules := compileProxyRules([]ProxyRule{
			{Header: "X-Forwarded-For", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "10.0.0.1:54321"
		r.Header.Set("X-Forwarded-For", "8.8.8.8, 203.0.113.9, 10.0.0.2")
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = resolveIP(r, rules)
		}
	})

	b.Run("Forwarded_3Hops", func(b *testing.B) {
		rules := compileProxyRules([]ProxyRule{
			{Header: HeaderForwarded, Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = "10.0.0.1:54321"
		r.Header.Set(HeaderForwarded, `for=8.8.8.8, for="203.0.113.9:4711";proto=https, for=10.0.0.2`)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = resolveIP(r, rules)
		}
	})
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
