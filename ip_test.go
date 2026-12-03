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
