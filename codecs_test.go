package mie

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
)

func xmlEncoder(any) ([]byte, error) { return []byte("<user>bob</user>"), nil }

func TestSendUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: xmlEncoder}}})
	r.Get("/user", func(c *Ctx, _ struct{}) map[string]string {
		return map[string]string{"name": "bob"}
	})

	tests := []struct {
		name     string
		accept   string
		wantCT   string
		wantBody string
	}{
		{"exact", MIMEXML, MIMEXML, "<user>bob</user>"},
		{"uppercase", "Application/XML", MIMEXML, "<user>bob</user>"},
		{"wildcard keeps json", MIMEAny, MIMEJSON, `{"name":"bob"}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/user", nil)
			req.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
			if got := rec.Body.String(); got != tc.wantBody {
				t.Fatalf("body = %q, want %q", got, tc.wantBody)
			}
		})
	}
}

// 媒体填了编码器即提供该格式：协商与编码都用这张表。
func TestSendConfiguredMedia(t *testing.T) {
	r := New(Config{Codecs: Codecs{Msgpack: Codec{Encode: func(any) ([]byte, error) {
		return []byte("msgpack"), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) map[string]string {
		return map[string]string{"name": "bob"}
	})

	req := httptest.NewRequest(http.MethodGet, "/user", nil)
	req.Header.Set(HeaderAccept, MIMEMsgpack)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEMsgpack {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEMsgpack)
	}
	if got := rec.Body.String(); got != "msgpack" {
		t.Fatalf("body = %q, want msgpack", got)
	}
}

// 显式格式声明的媒体类型同样走该媒体的编码器，与 Accept 无关。
func TestSendFormattedUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{Msgpack: Codec{Encode: func(any) ([]byte, error) {
		return []byte("msgpack"), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) (res *Msgpack[map[string]string]) {
		return res.With(map[string]string{"name": "bob"})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEMsgpack {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEMsgpack)
	}
	if got := rec.Body.String(); got != "msgpack" {
		t.Fatalf("body = %q, want msgpack", got)
	}
}

// Order 决定通配符下谁先命中。
func TestCodecsOrderControlsPriority(t *testing.T) {
	r := New(Config{Codecs: Codecs{
		TOML:    Codec{Encode: func(any) ([]byte, error) { return []byte("toml"), nil }},
		Msgpack: Codec{Encode: func(any) ([]byte, error) { return []byte("msgpack"), nil }},
		Order:   []string{MIMEMsgpack, MIMETOML},
	}})
	png := []byte("\x89PNG\r\n\x1a\nraw-bytes")
	r.Get("/png", func(c *Ctx, _ struct{}) []byte { return png })

	req := httptest.NewRequest(http.MethodGet, "/png", nil)
	req.Header.Set(HeaderAccept, MIMEAppAny)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if got := rec.Header().Get(HeaderContentType); got != MIMEMsgpack {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEMsgpack)
	}
	if got := rec.Body.String(); got != "msgpack" {
		t.Fatalf("body = %q, want msgpack", got)
	}
}

// resolve 的优先级：Order 里列出的在前，其余按声明序（JSON、XML、TOML、YAML、Msgpack、Protobuf、CBOR、BSON）。
func TestCodecsResolveOrder(t *testing.T) {
	enc := Encoder(func(any) ([]byte, error) { return nil, nil })

	tests := []struct {
		name string
		cfg  Codecs
		ord  []string
		want []string
	}{
		{"default", Codecs{}, nil, []string{MIMEJSON}},
		{"media appended", Codecs{Msgpack: Codec{Encode: enc}}, nil, []string{MIMEJSON, MIMEMsgpack}},
		{"declaration order", Codecs{YAML: Codec{Encode: enc}, TOML: Codec{Encode: enc}},
			nil, []string{MIMEJSON, MIMETOML, MIMEYAML}},
		{"order pulls media forward", Codecs{Msgpack: Codec{Encode: enc}}, []string{MIMEMsgpack},
			[]string{MIMEMsgpack, MIMEJSON}},
		{"order reorders configured", Codecs{XML: Codec{Encode: enc}}, []string{MIMEXML, MIMEJSON}, []string{MIMEXML, MIMEJSON}},
		{"order skips unimplemented", Codecs{}, []string{MIMEXML, MIMEMsgpack}, []string{MIMEJSON}},
		{"decode-only media not offered", Codecs{Msgpack: Codec{Decode: func([]byte, any) error { return nil }}},
			nil, []string{MIMEJSON}},
		{"all media", Codecs{
			XML: Codec{Encode: enc}, TOML: Codec{Encode: enc}, YAML: Codec{Encode: enc}, Msgpack: Codec{Encode: enc},
			Protobuf: Codec{Encode: enc}, CBOR: Codec{Encode: enc}, BSON: Codec{Encode: enc},
		}, nil, []string{
			MIMEJSON, MIMEXML, MIMETOML, MIMEYAML, MIMEMsgpack, MIMEProtobuf, MIMECBOR, MIMEBSON,
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.cfg
			f.Order = tc.ord
			f.resolve()
			if !slices.Equal(f.parsed, tc.want) {
				t.Fatalf("media = %v, want %v", f.parsed, tc.want)
			}
		})
	}
}

// Order 引用未知媒体或重复媒体是配置错误，构造时就 panic。
func TestCodecsOrderRejectsBadInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"unknown media", Config{Codecs: Codecs{Order: []string{"application/x-unknown"}}}},
		{"duplicate media", Config{Codecs: Codecs{Order: []string{MIMEJSON, MIMEJSON}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("New(%+v) did not panic", tc.cfg)
				}
			}()
			New(tc.cfg)
		})
	}
}

func TestSendEncoderOverridesBuiltinJSON(t *testing.T) {
	r := New(Config{Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
		return []byte(`{"custom":true}`), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) map[string]string {
		return map[string]string{"name": "bob"}
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != `{"custom":true}` {
		t.Fatalf("body = %q", got)
	}
}

// 只配一个格式不会清掉另一个：内置格式始终存在。
func TestNewKeepsDefaultJSONWhenOnlyXMLConfigured(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: func(any) ([]byte, error) {
		return []byte("<x/>"), nil
	}}}})
	r.Get("/u", func(c *Ctx, _ struct{}) xmlUser { return xmlUser{Name: "bob"} })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/u", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != `{"Name":"bob"}` {
		t.Fatalf("body = %q", got)
	}
}

// 每个 Codecs 字段都必须在 resolve() 的表里出现且映射到正确的媒体名：新增字段漏了映射行会在这里失败。
func TestCodecsEntriesCoversEveryMedia(t *testing.T) {
	typ := reflect.TypeFor[Codecs]()
	codecType := reflect.TypeFor[Codec]()
	marker := func(any) ([]byte, error) { return []byte("marker"), nil }
	want := map[string]string{
		"JSON": MIMEJSON, "XML": MIMEXML, "TOML": MIMETOML, "YAML": MIMEYAML,
		"Msgpack": MIMEMsgpack, "Protobuf": MIMEProtobuf, "CBOR": MIMECBOR, "BSON": MIMEBSON,
	}
	seen := make(map[string]bool)

	fields := 0
	for i := range typ.NumField() {
		if typ.Field(i).Type != codecType {
			continue
		}
		fields++
		name := typ.Field(i).Name

		var f Codecs
		reflect.ValueOf(&f).Elem().Field(i).Set(reflect.ValueOf(Codec{Encode: marker}))
		f.resolve()

		found := ""
		for _, media := range mediaOffers {
			codec, ok := f.exact(media)
			if !ok || codec.Encode == nil {
				continue
			}
			if b, err := codec.Encode(nil); err == nil && string(b) == "marker" {
				found = media
			}
		}
		if found != want[name] {
			t.Fatalf("field %s maps to %q, want %q", name, found, want[name])
		}
		if seen[found] {
			t.Fatalf("field %s reuses media %q", name, found)
		}
		seen[found] = true
	}

	if fields != len(want) {
		t.Fatalf("Codecs has %d Codec fields, test covers %d", fields, len(want))
	}
	if fields != len(mediaOffers) {
		t.Fatalf("Codecs has %d Codec fields, mediaOffers lists %d", fields, len(mediaOffers))
	}
}
