package commons

import (
	"encoding/base64"
	"fmt"
	"unicode/utf8"
)

const (
	// ServerMaxMessageBytes is the largest message that Nodeward, and the hub in front of it, accept
	// on the agent stream. A larger one ends the whole stream, so every request in flight on it
	// fails. It mirrors the limit of the server; change it only together with that limit.
	ServerMaxMessageBytes = 16 << 20
	// MaxReplyBytes is the largest message that this agent puts on the stream: 64 KiB below the
	// limit of the server, for the tag, the type and the framing.
	MaxReplyBytes = ServerMaxMessageBytes - 64<<10
	// MaxReplyBodyBytes is the largest text that can fit in a reply: base64 makes 4 bytes of 3.
	MaxReplyBodyBytes = MaxReplyBytes / 4 * 3
)

// ReplyTooLargeError reports an answer that does not fit on the stream. Conductor reads the two
// sizes from the text, which has the form that the node agent uses too.
type ReplyTooLargeError struct {
	Size int
	Type string
}

func (e *ReplyTooLargeError) Error() string {
	return fmt.Sprintf("REPLY_TOO_LARGE size=%d limit=%d type=%s: the answer is too large for the connection of the cluster agent; ask for less (a namespace, a label, a limit or a shorter time)",
		e.Size, MaxReplyBytes, e.Type)
}

// EncodedTextBytes is the size of body as a JSON string in base64, as JsonB64Encode writes it. A
// byte that is not text takes 6 bytes in JSON, so a binary body grows up to eight times. It needs
// no copy of the body.
func EncodedTextBytes(body []byte) int {
	size := 2
	for i := 0; i < len(body); {
		c := body[i]
		if c < utf8.RuneSelf {
			i++
			switch {
			case c == '"' || c == '\\' || c == '\n' || c == '\r' || c == '\t' || c == '\b' || c == '\f':
				size += 2
			case c < ' ' || c == '<' || c == '>' || c == '&':
				size += 6
			default:
				size++
			}
			continue
		}
		r, n := utf8.DecodeRune(body[i:])
		i += n
		if r == utf8.RuneError && n == 1 || r == '\u2028' || r == '\u2029' {
			size += 6
		} else {
			size += n
		}
	}
	return base64.StdEncoding.EncodedLen(size)
}
