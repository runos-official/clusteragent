package instructions

import (
	"io"

	"github.com/runos-official/clusteragent/commons"
)

// webReplyType is the type of the reply to WEB_REQUEST and WEB_REQUEST_FOLLOW.
const webReplyType = "WEB_REQUEST_RESPONSE"

// readWebBody reads an answer that must fit in one reply. An answer that cannot fit is refused
// before it is copied and encoded: that copy is what filled the memory of the pod (FCR 950).
func readWebBody(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, commons.MaxReplyBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) <= commons.MaxReplyBodyBytes {
		// The rest of the reply is the status line and the field names.
		const rest = 1 << 10
		if size := commons.EncodedTextBytes(body) + rest; size > commons.MaxReplyBytes {
			return nil, &commons.ReplyTooLargeError{Size: size, Type: webReplyType}
		}
		return body, nil
	}
	// The answer can be longer than what was read, so this is its smallest possible size.
	return nil, &commons.ReplyTooLargeError{Size: commons.EncodedTextBytes(body), Type: webReplyType}
}
