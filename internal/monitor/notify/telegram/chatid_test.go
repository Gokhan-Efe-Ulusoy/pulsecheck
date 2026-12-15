package telegram

import (
	"math"
	"strings"
	"testing"
)

func TestNormalizeChatID(t *testing.T) {
	tests := []struct {
		name    string
		in      any
		want    string
		wantErr bool
	}{
		{name: "int", in: 12345, want: "12345"},
		{name: "negative int", in: -1001234567890, want: "-1001234567890"},
		{name: "int64", in: int64(42), want: "42"},
		{name: "int32", in: int32(-7), want: "-7"},
		{name: "uint", in: uint(7), want: "7"},
		{name: "uint64", in: uint64(99), want: "99"},
		{name: "numeric string", in: "12345", want: "12345"},
		{name: "negative string", in: "-1001234567890", want: "-1001234567890"},
		{name: "trimmed", in: "  12345  ", want: "12345"},
		{name: "username", in: "@mychannel", want: "@mychannel"},
		{name: "username underscore", in: "@my_channel", want: "@my_channel"},
		{name: "username digits", in: "@channel123", want: "@channel123"},
		{name: "empty", in: "", wantErr: true},
		{name: "whitespace", in: "   ", wantErr: true},
		{name: "zero int", in: 0, wantErr: true},
		{name: "zero string", in: "0", wantErr: true},
		{name: "negative zero", in: "-0", wantErr: true},
		{name: "leading zeros", in: "000", wantErr: true},
		{name: "leading zeros canonical", in: "00123", want: "123"},
		{name: "out of range", in: "9223372036854775808", wantErr: true},
		{name: "plus sign", in: "+123", wantErr: true},
		{name: "letters", in: "abc", wantErr: true},
		{name: "space inside", in: "12 34", wantErr: true},
		{name: "at empty", in: "@", wantErr: true},
		{name: "at space", in: "@my channel", wantErr: true},
		{name: "at hyphen", in: "@my-channel", wantErr: true},
		{name: "nil", in: nil, wantErr: true},
		{name: "float", in: 1.5, wantErr: true},
		{name: "bool", in: true, wantErr: true},
		{name: "control", in: "12\n34", wantErr: true},
		{name: "uint64 overflow", in: uint64(math.MaxInt64) + 1, wantErr: true},
		{name: "too long", in: "@" + strings.Repeat("a", 65), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeChatID(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("NormalizeChatID(%#v) = %q, %v; wantErr %t", tt.in, got, err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("NormalizeChatID(%#v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
