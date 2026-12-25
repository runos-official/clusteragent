package commons

import (
	"strings"
	"testing"
)

func TestEncodedTextBytesIsTheSizeThatTheEncoderWrites(t *testing.T) {
	every := make([]byte, 0, 512)
	for c := range 256 {
		every = append(every, byte(c), 'x')
	}
	for _, body := range []string{"", "plain", "a\"b\\c\n\r\t\b\f\x00\x1f\x7f", "<a href=\"x\">&</a>", "é€😀", "\u2028\u2029", "\ufffd", "\xff\xfe", "cut \xe2\x82", string(every),
		strings.Repeat("x<\xff", 1000)} {
		encoded, err := JsonB64Encode(body)
		if err != nil {
			t.Fatal(err)
		}
		if got := EncodedTextBytes([]byte(body)); got != len(encoded) {
			t.Errorf("%.40q: %d, and the encoder writes %d", body, got, len(encoded))
		}
	}
}
