package agentstream

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
	"github.com/runos-official/clusteragent/commons"
)

// Nodeward refuses a message above 16 MiB and ends the whole stream with it, so every other
// request on the stream fails too.
const nodewardLimit = 16 << 20

// replyStream keeps the messages that reached the stream.
type replyStream struct {
	fakeBidiStream
	got []*l2sec.FromClusterAgent
}

func (s *replyStream) Send(msg *l2sec.FromClusterAgent) error {
	s.got = append(s.got, msg)
	return nil
}

func onStream(t *testing.T) *replyStream {
	t.Helper()
	stream, prev := &replyStream{}, currentLifetime.Load()
	currentLifetime.Store(newLifetime(stream))
	t.Cleanup(func() { currentLifetime.Store(prev) })
	return stream
}

func TestATooLargeReplyBecomesAnErrorForItsOwnRequest(t *testing.T) {
	stream, tag := onStream(t), uuid.New()
	respond(CurrentLifetime(), strings.Repeat("A", nodewardLimit), "WEB_REQUEST_RESPONSE", tag)
	if len(stream.got) != 1 {
		t.Fatalf("%d messages reached the stream, want 1", len(stream.got))
	}
	reply := stream.got[0]
	if reply.Type != "ERROR" || reply.Tag != tag.String() || len(reply.JsonB64) > 1024 {
		t.Fatalf("reply type %s, tag %s, %d bytes", reply.Type, reply.Tag, len(reply.JsonB64))
	}
	var body struct {
		ErrMsg string `json:"errMsg"`
	}
	if err := commons.JsonB64Decode(reply.JsonB64, &body); err != nil {
		t.Fatal(err)
	}
	// Conductor reads the two sizes from this text.
	if !strings.HasPrefix(body.ErrMsg, "REPLY_TOO_LARGE size=1677") || !strings.Contains(body.ErrMsg, " limit=16711680 type=WEB_REQUEST_RESPONSE: ") {
		t.Fatalf("error text = %q", body.ErrMsg)
	}
}

func TestAReplyBelowTheLimitIsSentAsItIs(t *testing.T) {
	stream := onStream(t)
	body := strings.Repeat("A", nodewardLimit-65*1024)
	respond(CurrentLifetime(), body, "WEB_REQUEST_RESPONSE", uuid.New())
	if len(stream.got) != 1 || stream.got[0].Type != "WEB_REQUEST_RESPONSE" || stream.got[0].JsonB64 != body {
		t.Fatal("a reply that fits was changed")
	}
}

func TestATooLargeMessageNeverReachesTheStream(t *testing.T) {
	stream := onStream(t)
	if err := SendToServer(&l2sec.FromClusterAgent{Type: "LOG", JsonB64: strings.Repeat("A", nodewardLimit)}); err == nil {
		t.Fatal("a message above the limit was sent")
	}
	if len(stream.got) != 0 {
		t.Fatal("the message reached the stream")
	}
}
