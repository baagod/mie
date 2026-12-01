package render

import (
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
