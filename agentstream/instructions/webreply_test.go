package instructions

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/runos-official/clusteragent/commons"
)

// countingReader reports how much of an answer was read.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestAnAnswerThatCannotFitInAReplyIsRefused(t *testing.T) {
	for name, body := range map[string][]byte{
		"text of 32 MiB": bytes.Repeat([]byte("a"), 32<<20),
		// A binary byte takes six bytes in JSON, so 3 MiB do not fit.
		"binary of 3 MiB": bytes.Repeat([]byte{0xff}, 3<<20),
	} {
		answer := &countingReader{r: bytes.NewReader(body)}
		_, err := readWebBody(answer)
		var tooLarge *commons.ReplyTooLargeError
		if !errors.As(err, &tooLarge) || tooLarge.Size <= commons.MaxReplyBytes || !strings.HasPrefix(err.Error(), "REPLY_TOO_LARGE size=") {
			t.Errorf("%s: err = %v", name, err)
		}
		if answer.n > commons.MaxReplyBodyBytes+1 {
			t.Errorf("%s: %d bytes were read", name, answer.n)
		}
	}
}

func TestAnAnswerThatFitsIsReadWhole(t *testing.T) {
	want := strings.Repeat("a", 12_000_000)
	body, err := readWebBody(strings.NewReader(want))
	if err != nil || string(body) != want {
		t.Fatalf("%d bytes, err %v", len(body), err)
	}
	encoded, err := commons.JsonB64Encode(map[string]string{"responseBody": want, "responseStatusCode": "200 OK"})
	if err != nil || len(encoded) > commons.MaxReplyBytes {
		t.Fatalf("the reply has %d bytes, err %v", len(encoded), err)
	}
}
