package agentstream

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
)

// stallingStream blocks every Send of a message with type STALL until release
// closes, as gRPC flow control does. It records each message that reached Send
// and answers all others at once when answer is set.
type stallingStream struct {
	fakeBidiStream
	stalled chan struct{} // one value for each Send that blocks
	release chan struct{}
	answer  func(*l2sec.FromClusterAgent)

	mu   sync.Mutex
	sent []string
}

func newStallingStream() *stallingStream {
	return &stallingStream{stalled: make(chan struct{}, 1), release: make(chan struct{})}
}

func (s *stallingStream) Send(msg *l2sec.FromClusterAgent) error {
	s.mu.Lock()
	s.sent = append(s.sent, msg.Type)
	s.mu.Unlock()
	if msg.Type == "STALL" {
		s.stalled <- struct{}{}
		<-s.release
		return nil
	}
	if s.answer != nil {
		s.answer(msg)
	}
	return nil
}

func (s *stallingStream) types() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// useStream makes stream the current control stream for the test.
func useStream(t *testing.T, stream *stallingStream) *Lifetime {
	t.Helper()
	prev := currentLifetime.Load()
	lt := newLifetime(stream)
	currentLifetime.Store(lt)
	t.Cleanup(func() { currentLifetime.Store(prev) })
	return lt
}

// answerOn answers every message on lt with a reply for its tag.
func answerOn(lt *Lifetime) func(*l2sec.FromClusterAgent) {
	return func(msg *l2sec.FromClusterAgent) {
		lt.deliverReply(msg.Tag, &l2sec.ToClusterAgent{Tag: msg.Tag, Type: "ECHO:" + msg.Type})
	}
}

// stallCurrentStream starts a request whose Send blocks and returns when it does.
func stallCurrentStream(t *testing.T, s *stallingStream) {
	t.Helper()
	go func() {
		_, _ = SendAndWaitForResponseWithTimeout(&l2sec.FromClusterAgent{Type: "STALL"}, 20*time.Millisecond)
	}()
	select {
	case <-s.stalled:
	case <-time.After(5 * time.Second):
		t.Fatal("the first send never reached the stream")
	}
}

// A request that waits behind a stalled send ends at its deadline for good: it
// does not reach the stream when the stalled send returns, and it leaves no
// goroutine and no waiter behind.
func TestSendBound_QueuedRequestIsNeverSentAfterItsDeadline(t *testing.T) {
	s := newStallingStream()
	lt := useStream(t, s)
	s.answer = answerOn(lt)
	stallCurrentStream(t, s)

	before := runtime.NumGoroutine()
	const queued = 25
	for i := 0; i < queued; i++ {
		_, err := SendAndWaitForResponseWithTimeout(&l2sec.FromClusterAgent{Type: "QUEUED"}, 2*time.Millisecond)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued request %d: err = %v, want DeadlineExceeded", i, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before+2 {
		t.Errorf("%d goroutines before and %d after %d timeouts: the queued sends stay behind the stalled one", before, got, queued)
	}

	close(s.release)
	if _, err := SendAndWaitForResponseWithTimeout(&l2sec.FromClusterAgent{Type: "NEXT"}, 5*time.Second); err != nil {
		t.Fatalf("a request after the stall: %v", err)
	}
	// A send that was still queued would run here.
	time.Sleep(50 * time.Millisecond)
	for _, typ := range s.types() {
		if typ == "QUEUED" {
			t.Fatalf("a request was sent after its deadline: %v", s.types())
		}
	}
	if n := countPending(lt); n != 0 {
		t.Errorf("%d waiters stay registered, want 0", n)
	}
}

// A stalled send belongs to its own stream. The replacement stream sends at once.
func TestSendBound_StalledStreamDoesNotHoldItsReplacement(t *testing.T) {
	old := newStallingStream()
	oldLifetime := useStream(t, old)
	stallCurrentStream(t, old)
	t.Cleanup(func() { close(old.release) })
	oldLifetime.end()

	next := newStallingStream()
	next.answer = answerOn(useStream(t, next))
	resp, err := SendAndWaitForResponseWithTimeout(&l2sec.FromClusterAgent{Type: "HEARTBEAT"}, time.Second)
	if err != nil {
		t.Fatalf("a request on the replacement stream: %v", err)
	}
	if resp.Type != "ECHO:HEARTBEAT" {
		t.Errorf("reply = %q, want the echo of the request", resp.Type)
	}
}

// A send with no deadline of its own, such as a job reply, ends with the stream
// it waits for.
func TestSendBound_QueuedSendEndsWithItsStream(t *testing.T) {
	s := newStallingStream()
	lt := useStream(t, s)
	stallCurrentStream(t, s)
	t.Cleanup(func() { close(s.release) })

	done := make(chan error, 1)
	go func() { done <- SendToServer(&l2sec.FromClusterAgent{Type: "QUEUED"}) }()
	time.Sleep(20 * time.Millisecond) // the send waits behind the stalled one
	lt.end()
	select {
	case err := <-done:
		if err == nil {
			t.Error("the queued send reports success on an ended stream")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the queued send still waits after its stream ended")
	}
}

// A request that waits for the end of its own Send stops waiting when the
// stream ends, long before its deadline.
func TestSendBound_RequestInFlightEndsWithItsStream(t *testing.T) {
	s := newStallingStream()
	lt := useStream(t, s)
	t.Cleanup(func() { close(s.release) })
	done := make(chan error, 1)
	go func() {
		_, err := SendAndWaitForResponseWithTimeout(&l2sec.FromClusterAgent{Type: "STALL"}, time.Minute)
		done <- err
	}()
	<-s.stalled
	lt.end()
	select {
	case err := <-done:
		if err == nil {
			t.Error("the request reports success on an ended stream")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the request still waits after its stream ended")
	}
}

// endsWhenAsked is a context that ends at the moment somebody starts to wait on
// it, once the reply is there. So the select that waits for the reply finds both
// cases ready each time.
type endsWhenAsked struct {
	context.Context
	cancel   context.CancelFunc
	answered atomic.Bool
}

func (c *endsWhenAsked) Done() <-chan struct{} {
	if c.answered.Load() {
		c.cancel()
	}
	return c.Context.Done()
}

// A reply that is there together with the end of the request is refused each
// time, not only when the select happens to look at the context first.
func TestSendBound_ReplyIsRefusedOnceTheRequestEnded(t *testing.T) {
	s := newStallingStream()
	lt := useStream(t, s)
	echo := answerOn(lt)
	accepted := 0
	const requests = 200
	for i := 0; i < requests; i++ {
		inner, cancel := context.WithCancel(context.Background())
		ctx := &endsWhenAsked{Context: inner, cancel: cancel}
		s.answer = func(msg *l2sec.FromClusterAgent) {
			echo(msg)
			ctx.answered.Store(true)
		}
		resp, err := SendAndWaitForResponse(ctx, &l2sec.FromClusterAgent{Type: "RECHECK"})
		if resp != nil {
			accepted++
		} else if !errors.Is(err, context.Canceled) {
			t.Fatalf("request %d: err = %v, want context.Canceled", i, err)
		}
		cancel()
	}
	if accepted > 0 {
		t.Errorf("%d of %d replies were accepted after the request ended", accepted, requests)
	}
}

// panickingStream panics in its first Send and works after that.
type panickingStream struct {
	fakeBidiStream
	sends atomic.Int32
}

func (s *panickingStream) Send(*l2sec.FromClusterAgent) error {
	if s.sends.Add(1) == 1 {
		panic("send")
	}
	return nil
}

// The handler of an instruction recovers a panic. The stream must still take
// the next message.
func TestSendBound_APanicInASendGivesTheTurnBack(t *testing.T) {
	lt := newLifetime(&panickingStream{})
	defer lt.end()
	func() {
		defer func() { _ = recover() }()
		_ = sendOnLifetime(context.Background(), lt, &l2sec.FromClusterAgent{Type: "PANICS"})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := sendOnLifetime(ctx, lt, &l2sec.FromClusterAgent{Type: "NEXT"}); err != nil {
		t.Errorf("the send after a panic: %v", err)
	}
}
