package xorigin

import "testing"

func TestValidateExact(t *testing.T) {
	valid := []string{
		"http://example.com",
		"https://example.com",
		"https://sub.example.com:8443",
		"http://localhost:3000",
		"http://127.0.0.1:8080",
		"http://[::1]",
		"https://[::1]:8443",
	}
	for _, raw := range valid {
		if err := ValidateExact(raw); err != nil {
			t.Errorf("ValidateExact(%q) unexpected error: %v", raw, err)
		}
	}

	invalid := []string{
		"",
		"null",
		"*",
		"https://*",
		"https://foo*.example.com",
		"https://*.example.com",
		"example.com",
		"ftp://example.com",
		"HTTP://example.com",
		"HTTPS://example.com",
		"https://example.com/",
		"https://example.com/path",
		"https://example.com?a=1",
		"https://example.com#frag",
		"https://user@example.com",
		"https://user:pass@example.com",
		"https://example.com:",
		"https://[::1]:",
		"https://example.com:abc",
		"https://",
		"https://:8080",
	}
	for _, raw := range invalid {
		if err := ValidateExact(raw); err == nil {
			t.Errorf("ValidateExact(%q) expected error, got nil", raw)
		}
	}
}

func TestParseWildcardAndMatch(t *testing.T) {
	invalidPatterns := []string{
		"",
		"https://example.com",
		"*",
		"https://*",
		"https://*.example.com/",
		"https://*.example.com?a=1",
		"https://*.example.com#frag",
		"https://*.example.com:",
		"https://*example.com",
		"https://***.example.com",
		"https://*.*.example.com",
		"https://a.*.example.com",
		"ftp://*.example.com",
		"https://*.",
		"https://*.user@example.com",
	}
	for _, p := range invalidPatterns {
		if _, err := ParseWildcard(p); err == nil {
			t.Errorf("ParseWildcard(%q) expected error, got nil", p)
		}
	}

	tests := []struct {
		pattern string
		origin  string
		want    bool
	}{
		{"https://*.example.com", "https://api.example.com", true},
		{"https://*.example.com", "https://a-1.example.com", true},
		{"https://*.example.com", "https://z09.example.com", true},
		{"https://*.example.com", "https://example.com", false},
		{"https://*.example.com", "https://a.b.example.com", false},
		{"https://*.example.com", "http://api.example.com", false},
		{"https://*.example.com", "https://.example.com", false},
		{"https://*.example.com", "https://api..example.com", false},
		{"https://*.example.com", "https://API.example.com", false},
		{"https://*.example.com", "https://a_b.example.com", false},
		{"https://*.example.com", "https://evil@api.example.com", false},
		{"https://*.example.com", "https://api.example.com:8443", false},
		{"https://*.example.com:8443", "https://api.example.com:8443", true},
		{"https://*.example.com:8443", "https://api.example.com", false},
		{"https://**.example.com", "https://api.example.com", true},
		{"https://**.example.com", "https://a.b.c.example.com", true},
		{"https://**.example.com", "https://example.com", false},
		{"https://**.example.com", "https://a..b.example.com", false},
		{"https://**.example.com", "https://a..example.com", false},
		{"https://**.example.com", "https://.a.example.com", false},
		{"https://**.example.com", "https://a.example.com?x=1", false},
		{"https://**.example.com", "https://a.example.com#x", false},
		{"https://**.example.com", "https://a:b.example.com", false},
	}

	for _, tc := range tests {
		s, err := ParseWildcard(tc.pattern)
		if err != nil {
			t.Fatalf("ParseWildcard(%q) unexpected error: %v", tc.pattern, err)
		}
		if got := s.Match(tc.origin); got != tc.want {
			t.Errorf("(%q).Match(%q) = %v, want %v", tc.pattern, tc.origin, got, tc.want)
		}
	}
}

func TestSubdomainMatchZeroAlloc(t *testing.T) {
	s, err := ParseWildcard("https://**.example.com:8443")
	if err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(100, func() {
		if !s.Match("https://a.b.c.example.com:8443") {
			t.Fatal("expected match")
		}
	})
	if allocs != 0 {
		t.Errorf("Match allocs = %v, want 0", allocs)
	}
}

func TestSubdomainZeroValueSafe(t *testing.T) {
	var zero Subdomain
	for _, o := range []string{"", "https://example.com", "https://a.example.com", "a"} {
		if zero.Match(o) {
			t.Errorf("zero Subdomain.Match(%q) = true, want false", o)
		}
	}
}

func FuzzOrigin(f *testing.F) {
	f.Add("https://*.example.com", "https://api.example.com")
	f.Add("https://**.example.com:8443", "https://a.b.example.com:8443")
	f.Add("http://*.localhost:3000", "http://sub.localhost:3000")
	f.Add("https://example.com", "https://evil@example.com")
	f.Add("https://*.*.example.com", "https://a..b.example.com")
	f.Add("", "null")

	f.Fuzz(func(t *testing.T, pattern, reqOrigin string) {
		_ = ValidateExact(reqOrigin)
		s, err := ParseWildcard(pattern)
		if err != nil {
			return
		}
		// 排除 https://*.[::1] 等本身拼上子域也非法的配置误写，专注验证运行期 Match 不放行注入 Origin。
		if ValidateExact(s.prefix+"a"+s.suffix) != nil {
			return
		}
		if s.Match(reqOrigin) {
			// 安全不变量：对合法通配规则，任何被放行的 Origin 本身必须是严格合法的 Exact Origin。
			if err := ValidateExact(reqOrigin); err != nil {
				t.Fatalf("pattern %q matched invalid origin %q: %v", pattern, reqOrigin, err)
			}
		}
	})
}
