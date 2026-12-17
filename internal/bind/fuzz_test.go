package bind

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func FuzzKVBagParse(f *testing.F) {
	f.Add("")
	f.Add("a=1&b=2")
	f.Add("a=1&a=2&b=")
	f.Add("k=%E4%B8%AD%E6%96%87&plus=a+b")
	f.Add("a=1;b=2")
	f.Add("bad=%ZZ")
	f.Add("ok=1&bad=%ZZ")
	f.Add(strings.Repeat("k=1&", 65) + "bad=%ZZ")
	f.Add("&&=&=v")
	f.Add(strings.Repeat("k=1&", 70))
	f.Add(strings.Repeat("k=1&", 9999) + "k=1")  // 恰好 10000 个参数
	f.Add(strings.Repeat("k=1&", 10000) + "k=1") // 10001 个参数，超过上限

	f.Fuzz(func(t *testing.T, raw string) {
		var bag kvBag
		err := bag.parse(raw)
		std, stdErr := url.ParseQuery(raw)

		if (err != nil) != (stdErr != nil) {
			t.Fatalf("parse(%q) err=%v, url.ParseQuery err=%v", raw, err, stdErr)
		}
		if err != nil {
			if len(bag.kv) != 0 || bag.m != nil {
				t.Fatalf("parse(%q) failed but left dirty bag: kv=%v m=%v", raw, bag.kv, bag.m)
			}
			return
		}

		var buf []string
		total := 0
		for k, want := range std {
			total += len(want)
			got, ok := bag.lookup(k, &buf)
			if !ok || !slices.Equal(got, want) {
				t.Fatalf("parse(%q) lookup(%q) = (%q, %v), want (%q, true)", raw, k, got, ok, want)
			}
		}
		if bag.m != nil {
			if len(bag.m) != len(std) {
				t.Fatalf("parse(%q) map key count = %d, want %d", raw, len(bag.m), len(std))
			}
		} else if len(bag.kv) != total {
			t.Fatalf("parse(%q) kv count = %d, want %d", raw, len(bag.kv), total)
		}
	})
}

func FuzzBindCookie(f *testing.F) {
	f.Add("sid=abc")
	f.Add(`sid="abc"; other=123`)
	f.Add("sid=1; sid=2; noval")
	f.Add("sid=a\"b; sid=ok")
	f.Add(" ; sid = spaced ; ")
	f.Add("sid=1\nsid=2")
	f.Add(strings.Repeat("a=1;", 3001))
	f.Add(strings.Repeat(";", 1501) + "\n" + strings.Repeat(";", 1501))
	f.Add(strings.Repeat("a=1;", 2999) + "sid=ok") // 恰好 3000 段
	f.Add(strings.Repeat("a=1;", 3000) + "sid=ok") // 3001 段，超过上限

	type in struct {
		Sid []string `cookie:"sid"`
	}
	p, err := PlanFor(reflect.TypeFor[in]())
	if err != nil {
		f.Fatal(err)
	}

	f.Fuzz(func(t *testing.T, header string) {
		check := func(lines []string) {
			req := &http.Request{Header: http.Header{"Cookie": lines}}
			var got in
			err := p.bindCookie(req, reflect.ValueOf(&got).Elem())

			count := 0
			for _, line := range lines {
				count += strings.Count(line, ";") + 1
			}
			if count > maxCookies {
				if err == nil {
					t.Fatalf("bindCookie with %d segments returned nil error", count)
				}
				return
			}
			if err != nil {
				t.Fatalf("bindCookie(%q) unexpected error: %v", lines, err)
			}

			// bindCookie 按 RFC 6265 刻意忽略不含 '=' 的片段；其余语义与 net/http readCookies 对齐。
			filtered := make([]string, 0, len(lines))
			for _, line := range lines {
				var withEq []string
				for seg := range strings.SplitSeq(line, ";") {
					if strings.ContainsRune(seg, '=') {
						withEq = append(withEq, seg)
					}
				}
				filtered = append(filtered, strings.Join(withEq, ";"))
			}
			stdReq := &http.Request{Header: http.Header{"Cookie": filtered}}
			var want []string
			for _, c := range stdReq.Cookies() {
				if c.Name == "sid" {
					want = append(want, c.Value)
				}
			}
			if !slices.Equal(got.Sid, want) {
				t.Fatalf("bindCookie(%q) = %q, req.Cookies(withEq) want %q", lines, got.Sid, want)
			}
		}

		check([]string{header})
		if a, b, hasSep := strings.Cut(header, "\n"); hasSep {
			check([]string{a, b})
		}
	})
}
