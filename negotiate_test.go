package mie

import "testing"

func TestNegotiate(t *testing.T) {
	offered := []string{MIMEJSON, MIMEXML}
	cases := []struct {
		name     string
		accept   string
		ownMedia string
		offered  []string
		want     string
	}{
		{"no accept", "", MIMEJSON, offered, MIMEJSON},
		{"any", MIMEAny, MIMEJSON, offered, MIMEJSON},
		{"exact own", MIMEJSON, MIMEJSON, offered, MIMEJSON},
		{"exact offered", MIMEXML, MIMEJSON, offered, MIMEXML},
		{"exact offered without own", MIMEXML, "", offered, MIMEXML},
		{"parameterized own beats offered", "text/plain", MIMEText, []string{"text/plain"}, MIMEText},
		{"params stripped", "application/json; charset=utf-8", MIMEJSON, offered, MIMEJSON},
		{"q stripped", "application/json;q=0.8", MIMEJSON, offered, MIMEJSON},
		{"q ignored", "application/json;q=0", MIMEJSON, offered, MIMEJSON},
		{"family wildcard", "text/*", MIMEText, offered, MIMEText},
		{"app wildcard picks offered", "application/*", MIMEText, offered, MIMEJSON},
		{"trailing star non-wildcard", "application/j*", "", offered, ""},
		{"skip miss", "text/html, */*", MIMEJSON, offered, MIMEJSON},
		{"miss", "text/csv", MIMEJSON, offered, ""},
		{"nothing offered", "application/xml", MIMEJSON, nil, ""},
		{"structured suffix", "application/vnd.api+json", "", offered, MIMEJSON},
		{"shortest structured suffix", "a/b+c", "a/c", nil, "a/c"},
		{"empty suffix prefix", "application/+json", "", offered, ""},
		{"empty suffix tail", "application/vnd+", "", offered, ""},
		{"empty major", "/vnd+json", "", offered, ""},
		{"quoted comma ignored", `text/csv;foo="x, application/json"`, "", offered, ""},
		{"quoted escaped quote", `text/csv;foo="a\", application/json;q=1"`, "", offered, ""},
		{"quoted escaped quote then match", `text/csv;foo="a\"b", application/xml`, "", offered, MIMEXML},
		{"quoted escaped backslash then close quote", `text/csv;foo="a\\", application/xml`, "", offered, MIMEXML},
		{"quoted comma then match", `text/csv;foo="x, y", application/xml`, "", offered, MIMEXML},
		{"quoted first match early stop", `application/json;foo="x, y", application/xml`, "", offered, MIMEJSON},
		{"empty segment", ", application/json", "", offered, MIMEJSON},
		{"unquoted backslash before comma", `text/csv;foo=a\,application/json`, "", offered, MIMEJSON},
		{"quoted trailing backslash", `text/csv;foo="a\`, "", offered, ""},
		{"quoted trailing backslash match", `application/json;foo="a\`, "", offered, MIMEJSON},
		{"unclosed quote comma trailing backslash", `text/plain;p="a,b\`, MIMEText, offered, MIMEText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := negotiate([]string{tc.accept}, tc.ownMedia, tc.offered); got != tc.want {
				t.Fatalf("negotiate(%q, %q, %v) = %q, want %q", tc.accept, tc.ownMedia, tc.offered, got, tc.want)
			}
		})
	}
	if got := negotiate(nil, "", offered); got != MIMEJSON {
		t.Fatalf("negotiate(nil, %q, %v) = %q, want %q", "", offered, got, MIMEJSON)
	}
	if got := negotiate([]string{"text/html", "application/xml"}, "", offered); got != MIMEXML {
		t.Fatalf("negotiate(multi-header) = %q, want %q", got, MIMEXML)
	}
	if got := negotiate([]string{`text/csv;foo="unclosed`, MIMEJSON}, "", offered); got != MIMEJSON {
		t.Fatalf("negotiate(unclosed-quote-multi-header) = %q, want %q", got, MIMEJSON)
	}
	for _, bad := range []string{"application/vnd+", "/vnd+json"} {
		if major, suffix := suffixMedia(bad); major != "" || suffix != "" {
			t.Fatalf("suffixMedia(%q) = (%q, %q), want (\"\", \"\")", bad, major, suffix)
		}
	}
}

// 锁定：多行 Accept 协商直接遍历切片零堆分配（退回 strings.Join 会触发分配）。
func TestNegotiateMultiHeaderZeroAlloc(t *testing.T) {
	accepts := []string{"text/html;q=0.9", "application/xml;q=0.8"}
	offered := []string{MIMEJSON, MIMEXML}
	var got string
	if allocs := testing.AllocsPerRun(100, func() {
		got = negotiate(accepts, "", offered)
	}); allocs != 0 {
		t.Fatalf("negotiate(multi-header) allocs = %v, want 0", allocs)
	}
	if got != MIMEXML {
		t.Fatalf("got = %q, want %q", got, MIMEXML)
	}
}

func BenchmarkNegotiateMultiHeader(b *testing.B) {
	accepts := []string{"text/html;q=0.9", "application/xml;q=0.8"}
	offered := []string{MIMEJSON, MIMEXML}
	b.ReportAllocs()
	for b.Loop() {
		if negotiate(accepts, "", offered) != MIMEXML {
			b.Fatal("unexpected negotiate result")
		}
	}
}
