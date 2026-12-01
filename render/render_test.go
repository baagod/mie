package render

import (
	"testing"

	"github.com/baagod/mie"
)

func TestConstructors(t *testing.T) {
	v := struct{ Name string }{Name: "bob"}
	tests := []struct {
		name  string
		got   mie.F[struct{ Name string }]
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
		if tt.got.Media != tt.media {
			t.Errorf("%s: media = %q, want %q", tt.name, tt.got.Media, tt.media)
		}
		if tt.got.Value != v {
			t.Errorf("%s: value = %#v, want %#v", tt.name, tt.got.Value, v)
		}
	}
}
