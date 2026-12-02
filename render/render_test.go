package render

import (
	"bytes"
	"testing"

	"github.com/baagod/mie"
)

func TestConstructors(t *testing.T) {
	v := struct{ Name string }{Name: "bob"}
	tests := []struct {
		name  string
		got   *mie.Result[struct{ Name string }]
		media string
	}{
		{"json", JSON(v), mie.MIMEJSON},
		{"xml", XML(v), mie.MIMEXML},
		{"toml", TOML(v), mie.MIMETOML},
		{"yaml", YAML(v), mie.MIMEYAML},
		{"msgpack", MsgPack(v), mie.MIMEMsgPack},
		{"protobuf", Protobuf(v), mie.MIMEProtobuf},
		{"cbor", CBOR(v), mie.MIMECBOR},
		{"bson", BSON(v), mie.MIMEBSON},
	}

	for _, tt := range tests {
		if got := tt.got.Media(); got != tt.media {
			t.Errorf("%s: media = %q, want %q", tt.name, got, tt.media)
		}
		data, err := tt.got.Split()
		if err != nil {
			t.Errorf("%s: err = %v", tt.name, err)
		}
		if data != v {
			t.Errorf("%s: value = %#v, want %#v", tt.name, data, v)
		}
	}
}

// 原样构造器只声明媒体：没有编码器的媒体由 Send 按 string/[]byte 直接写出。
func TestRawConstructors(t *testing.T) {
	for name, tt := range map[string]struct {
		got   *mie.Result[string]
		media string
		value string
	}{
		"html":     {HTML("<h1>hi</h1>"), mie.MIMETextHTMLUTF8, "<h1>hi</h1>"},
		"text":     {Text("hi"), mie.MIMETextPlainUTF8, "hi"},
		"markdown": {Markdown("# hi"), mie.MIMEMarkdown, "# hi"},
		"raw":      {Raw("text/csv", "a,b"), "text/csv", "a,b"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tt.got.Media(); got != tt.media {
				t.Errorf("media = %q, want %q", got, tt.media)
			}

			data, err := tt.got.Split()
			if err != nil {
				t.Fatalf("err = %v", err)
			}

			if data != tt.value {
				t.Errorf("value = %#v, want %#v", data, tt.value)
			}
		})
	}
}

func TestRawBytes(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n")
	got := Raw("image/png", png)

	if got.Media() != "image/png" {
		t.Fatalf("media = %q, want image/png", got.Media())
	}

	data, err := got.Split()
	if err != nil {
		t.Fatalf("err = %v", err)
	}

	if !bytes.Equal(data.([]byte), png) {
		t.Fatalf("value = %q, want %q", data, png)
	}
}
