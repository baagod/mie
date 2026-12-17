package mie

import (
	"net/netip"
	"strings"
	"testing"
)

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
