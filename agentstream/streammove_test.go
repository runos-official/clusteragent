package agentstream

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/runos-official/clusteragent/agentstream/instructions"
	"github.com/runos-official/clusteragent/agentstream/l2sec"
	"github.com/runos-official/clusteragent/siblings"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// hubStream is one connection as nodehub serves it. The test sends messages
// with in and ends it with fail. It answers heartbeats while answers is true.
type hubStream struct {
	grpc.ClientStream
	ctx        context.Context
	in         chan *l2sec.ToClusterAgent
	fail       chan error
	answers    atomic.Bool
	sendFails  atomic.Bool
	hang       chan struct{} // non-nil: Send waits for it or for the end
	heartbeats atomic.Int32
	closed     atomic.Bool // CloseSend ran
	over       atomic.Bool // the stream context ended
	mu         sync.Mutex
	replies    []string
}

func newHubStream(answers bool) *hubStream {
	s := &hubStream{in: make(chan *l2sec.ToClusterAgent, 100), fail: make(chan error, 1)}
	s.answers.Store(answers)
	return s
}

func (s *hubStream) Send(m *l2sec.FromClusterAgent) error {
	if s.sendFails.Load() {
		return errors.New("transport is closing")
	}
	if m.Type != "ClusterAgentHeartbeatToServer" {
		s.mu.Lock()
		s.replies = append(s.replies, m.Tag)
		s.mu.Unlock()
		return nil
	}
	s.heartbeats.Add(1)
	if s.hang != nil {
		select {
		case <-s.hang:
		case <-s.ctx.Done():
			return s.ctx.Err()
		}
	}
	if s.answers.Load() {
		s.in <- &l2sec.ToClusterAgent{Tag: m.Tag, Type: "ClusterAgentHeartbeatAck"}
	}
	return nil
}

func (s *hubStream) Recv() (*l2sec.ToClusterAgent, error) {
	select {
	case <-s.ctx.Done():
		return nil, status.Error(codes.Canceled, "context canceled")
	case err := <-s.fail:
		return nil, err
	case m := <-s.in:
		return m, nil
	}
}

func (s *hubStream) CloseSend() error { s.closed.Store(true); return nil }

func (s *hubStream) replied(tag string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.replies, tag)
}

type hubClient struct {
	l2sec.NodewardClient
	stream *hubStream
}

func (c hubClient) ClusterAgentStream(ctx context.Context, _ ...grpc.CallOption) (grpc.BidiStreamingClient[l2sec.FromClusterAgent, l2sec.ToClusterAgent], error) {
	c.stream.ctx = ctx
	context.AfterFunc(ctx, func() { c.stream.over.Store(true) })
	return c.stream, nil
}

// moveRig is an agent with the stream old up. A dial of the move gets next.
type moveRig struct {
	sm        *streamManager
	old, next *hubStream
	dials     atomic.Int32
	ended     chan error
}

func isCurrent(s *hubStream) bool {
	lt := CurrentLifetime()
	return lt.Live() && lt.stream == grpc.BidiStreamingClient[l2sec.FromClusterAgent, l2sec.ToClusterAgent](s)
}

func newMoveRig(t *testing.T, next *hubStream) *moveRig {
	t.Helper()
	resetHandoverState(t)
	r := &moveRig{old: newHubStream(true), next: next, ended: make(chan error, 1)}
	before := &TLSData{TLSCert: []byte("before")}
	r.sm = &streamManager{
		client: hubClient{stream: r.old}, clusterAgentTLS: before, streamTLS: before,
		renewed: make(chan struct{}, 1), heartbeatInterval: 10 * time.Millisecond,
		moveTiming: &moveTiming{spread: time.Millisecond, busy: 5 * time.Millisecond, firstNote: time.Hour, nextNote: time.Hour, proof: time.Second, oldWork: 5 * time.Second, quiet: 20 * time.Millisecond, flush: 20 * time.Millisecond},
	}
	r.sm.dialStream = func(_ context.Context, tlsData *TLSData) (l2sec.NodewardClient, *grpc.ClientConn, error) {
		if tlsData == before {
			t.Error("the move dialled with the old certificate")
		}
		r.dials.Add(1)
		return hubClient{stream: r.next}, nil, nil
	}
	return r
}

func (r *moveRig) start(t *testing.T) {
	t.Helper()
	go func() { r.ended <- r.sm.establishAndMaintainStream() }()
	eventually(t, "the first stream", func() bool { return isCurrent(r.old) && r.old.heartbeats.Load() > 0 })
	t.Cleanup(func() {
		for _, s := range []*hubStream{r.old, r.next} {
			select {
			case s.fail <- errors.New("test over"):
			default:
			}
		}
		eventually(t, "no heartbeat goroutine left", func() bool { return activeHeartbeats.Load() == 0 })
	})
}

func (r *moveRig) requireStillUp(t *testing.T) {
	t.Helper()
	select {
	case err := <-r.ended:
		t.Fatalf("the agent left its stream (%v), so it reconnects", err)
	default:
	}
}

const blockingType = "TEST_STREAM_MOVE_WORK"

// blockingWork is what the instruction blockingType does now. The instruction is
// registered once: a late reply of an earlier test still reads the map of
// instructions, so no test may change that map.
var blockingWork atomic.Pointer[func()]

func init() {
	instructions.Map[blockingType] = func(string) (string, string, error) {
		if work := blockingWork.Load(); work != nil {
			(*work)()
		}
		return "DONE", "", nil
	}
}

// blockingHandler gives an instruction that runs until release is called.
func blockingHandler(t *testing.T) (instruction *l2sec.ToClusterAgent, running *atomic.Bool, release func()) {
	t.Helper()
	running, wait := &atomic.Bool{}, make(chan struct{})
	work := func() {
		running.Store(true)
		<-wait
	}
	blockingWork.Store(&work)
	release = sync.OnceFunc(func() { close(wait) })
	t.Cleanup(release)
	return &l2sec.ToClusterAgent{Tag: uuid.NewString(), Type: blockingType}, running, release
}

func TestRenewedCertificateMovesTheStream(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.start(t)
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the new stream", func() bool { return isCurrent(r.next) })
	eventually(t, "the end of the old stream", func() bool { return r.old.closed.Load() && r.old.over.Load() })
	beats := r.next.heartbeats.Load()
	eventually(t, "heartbeats on the new stream only", func() bool {
		return r.next.heartbeats.Load() > beats+2 && activeHeartbeats.Load() == 1
	})
	r.requireStillUp(t)
	if n := r.dials.Load(); n != 1 {
		t.Errorf("%d dials, want 1", n)
	}
}

// An upload holds the Lifetime that brought its permit and checks it again
// before it writes. A move must not end that permit in the middle.
func TestAPermitOutlivesTheMoveForAMoment(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.sm.moveTiming.quiet = 300 * time.Millisecond
	r.start(t)
	permit := CurrentLifetime()
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the new stream", func() bool { return isCurrent(r.next) })
	time.Sleep(100 * time.Millisecond)
	if !permit.Live() {
		t.Error("the move ended the permit at once")
	}
	eventually(t, "the end of the permit", func() bool { return !permit.Live() && r.old.over.Load() })
}

// nodehub ends the replaced stream with ABORTED. That is no reason to connect
// again or to step aside: the agent did it itself.
func TestTheEndOfTheReplacedStreamStartsNothing(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.sm.moveTiming.flush = time.Second
	r.start(t)
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the new stream", func() bool { return isCurrent(r.next) })
	r.old.fail <- status.Error(codes.Aborted, replacedMessage)
	eventually(t, "the end of the old stream", func() bool { return r.old.over.Load() })
	time.Sleep(30 * time.Millisecond)
	r.requireStillUp(t)
	if Displaced() || !isCurrent(r.next) {
		t.Error("the agent stepped aside or left the new stream")
	}
}

// The server checks the certificate in the stream handler, so a refusal comes
// with the first Recv and not at the dial.
func TestRefusedCertificateLeavesTheOldStreamInUse(t *testing.T) {
	for name, next := range map[string]*hubStream{"refused": newHubStream(false), "no answer": newHubStream(false)} {
		t.Run(name, func(t *testing.T) {
			r := newMoveRig(t, next)
			r.sm.moveTiming.proof = 50 * time.Millisecond
			if name == "refused" {
				next.fail <- status.Error(codes.Unauthenticated, "certificate has been revoked")
			}
			r.start(t)
			r.sm.useRenewedTLS(&TLSData{})
			eventually(t, "the end of the new stream", func() bool { return r.dials.Load() == 1 && next.over.Load() })
			beats := r.old.heartbeats.Load()
			eventually(t, "heartbeats on the old stream", func() bool { return r.old.heartbeats.Load() > beats+3 })
			if !isCurrent(r.old) || CurrentLifetime().retired.Load() {
				t.Error("the old stream is not the current one any more")
			}
			r.requireStillUp(t)
			if n := r.dials.Load(); n != 1 {
				t.Errorf("%d dials at once, want one and then a wait", n)
			}
		})
	}
}

// nodehub accepted the new stream, so it retired the old one, and then ended
// the new one. The old one is dead, and the normal reconnect must run.
func TestAcceptedAndThenEndedStreamEndsInAReconnect(t *testing.T) {
	next := newHubStream(false)
	r := newMoveRig(t, next)
	r.start(t)
	next.fail <- status.Error(codes.Unavailable, "could not report the connection")
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the end of the new stream", next.over.Load)
	r.requireStillUp(t)
	r.old.sendFails.Store(true)
	select {
	case <-r.ended:
	case <-time.After(2 * time.Second):
		t.Fatal("the agent stays on a stream that the server does not use")
	}
}

func TestNoMoveWhileWorkRuns(t *testing.T) {
	t.Run("an instruction", func(t *testing.T) {
		r := newMoveRig(t, newHubStream(true))
		r.start(t)
		work, running, release := blockingHandler(t)
		r.old.in <- work
		eventually(t, "the work", running.Load)
		r.sm.useRenewedTLS(&TLSData{})
		time.Sleep(60 * time.Millisecond)
		if r.dials.Load() != 0 || !isCurrent(r.old) {
			t.Fatal("the stream moved while an instruction ran")
		}
		release()
		eventually(t, "the move after the work", func() bool { return isCurrent(r.next) })
		if !r.old.replied(work.Tag) {
			t.Error("the reply did not go out on the old stream")
		}
	})
	t.Run("a request of the agent itself", func(t *testing.T) {
		r := newMoveRig(t, newHubStream(true))
		r.start(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() { _, _ = SendAndWaitForResponse(ctx, &l2sec.FromClusterAgent{Type: "RECHECK"}) }()
		eventually(t, "the request", func() bool { return len(CurrentLifetime().work.running()) > 0 })
		r.sm.useRenewedTLS(&TLSData{})
		time.Sleep(60 * time.Millisecond)
		if r.dials.Load() != 0 {
			t.Fatal("the stream moved while a request waited for its answer")
		}
		cancel()
		eventually(t, "the move after the request", func() bool { return isCurrent(r.next) })
	})
}

// Work that starts in the last moment: the waiter for its reply belongs to the
// old connection, and the old stream stays until the reply is out. A request
// of the agent gets no answer there any more, so it ends at once.
func TestWorkOfTheLastMomentAnswersOnTheOldStream(t *testing.T) {
	r := newMoveRig(t, newHubStream(false))
	r.start(t)
	work, running, release := blockingHandler(t)
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the first heartbeat on the new stream", func() bool { return r.next.heartbeats.Load() == 1 })
	r.old.in <- work
	eventually(t, "the work", running.Load)
	asked := make(chan error, 1)
	go func() {
		_, err := SendAndWaitForResponse(context.Background(), &l2sec.FromClusterAgent{Type: "RECHECK"})
		asked <- err
	}()
	eventually(t, "the request", func() bool { return len(CurrentLifetime().work.running()) == 2 })

	r.next.answers.Store(true)
	r.next.in <- &l2sec.ToClusterAgent{Tag: uuid.NewString(), Type: "ClusterAgentHeartbeatAck"}
	eventually(t, "the new stream", func() bool { return isCurrent(r.next) })
	select {
	case err := <-asked:
		if err == nil {
			t.Error("the request on the retired stream got an answer")
		}
	case <-time.After(time.Second):
		t.Error("the request waits on a stream that brings no answer")
	}
	time.Sleep(50 * time.Millisecond)
	if r.old.closed.Load() || r.old.over.Load() {
		t.Fatal("the old stream ended while its work ran")
	}
	release()
	eventually(t, "the reply on the old stream", func() bool { return r.old.replied(work.Tag) })
	if r.next.replied(work.Tag) {
		t.Error("the reply went out on the new stream, where nothing waits for it")
	}
	eventually(t, "the end of the old stream", func() bool { return r.old.closed.Load() && r.old.over.Load() })
}

// An instruction can come before the answer to the heartbeat. A scoped one is
// dropped in silence when its stream is not the current one.
func TestTheFirstMessageOnTheNewStreamIsNotLost(t *testing.T) {
	r := newMoveRig(t, newHubStream(false))
	r.start(t)
	first := &l2sec.ToClusterAgent{Tag: uuid.NewString(), Type: getScopedDeploymentCapabilities}
	r.next.in <- first
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the reply to the first instruction", func() bool { return r.next.replied(first.Tag) })
	if !isCurrent(r.next) {
		t.Error("the instruction did not make the new stream the current one")
	}
}

// A Send that hangs on the old stream must not hold the new one.
func TestAHangingSendOnTheOldStreamDoesNotStopTheNewOne(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.old.hang = make(chan struct{})
	r.start(t)
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "heartbeats on the new stream", func() bool { return isCurrent(r.next) && r.next.heartbeats.Load() > 3 })
	eventually(t, "the end of the old stream", func() bool { return r.old.over.Load() })
	r.requireStillUp(t)
}

// In a rolling update the old pod must not take the connection back. The new
// pod runs, and may not be Ready yet.
func TestNoMoveBesideANewerPodOrWithoutThePodList(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		pods []siblings.Pod
		err  error
	}{
		"newer pod runs": {pods: []siblings.Pod{{Name: "agent-a", Created: now, Running: true, Ready: true},
			{Name: "agent-b", Created: now.Add(time.Minute), Running: true}}},
		"pods can not be read": {err: errors.New("the API server is not available")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMoveRig(t, newHubStream(true))
			var reads atomic.Int32
			r.sm.handover = &handover{self: "agent-a", checkEvery: time.Hour, sleep: time.Sleep, resumeAfter: 1,
				list: func(context.Context) ([]siblings.Pod, error) { reads.Add(1); return tc.pods, tc.err }}
			r.start(t)
			r.sm.useRenewedTLS(&TLSData{})
			eventually(t, "a few looks at the pods", func() bool { return reads.Load() > 3 })
			if r.dials.Load() != 0 || !isCurrent(r.old) {
				t.Error("the agent moved its stream")
			}
		})
	}
}

// The pods are read again after the dial, because a newer pod can start in
// that time.
func TestNoMoveWhenANewerPodStartsDuringTheDial(t *testing.T) {
	now := time.Now()
	r := newMoveRig(t, newHubStream(true))
	r.sm.handover = &handover{self: "agent-a", checkEvery: time.Hour, sleep: time.Sleep, resumeAfter: 1,
		list: func(context.Context) ([]siblings.Pod, error) {
			pods := []siblings.Pod{{Name: "agent-a", Created: now, Running: true, Ready: true}}
			if r.dials.Load() > 0 {
				pods = append(pods, siblings.Pod{Name: "agent-b", Created: now.Add(time.Minute), Running: true})
			}
			return pods, nil
		}}
	r.start(t)
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the dial", func() bool { return r.dials.Load() == 1 })
	time.Sleep(60 * time.Millisecond)
	if r.next.heartbeats.Load() != 0 || !isCurrent(r.old) || r.dials.Load() != 1 {
		t.Error("the agent used a new stream beside a newer pod")
	}
}

func TestNoMoveWhenWorkStartsWhileThePodsAreRead(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	work, running, release := blockingHandler(t)
	r.sm.handover = &handover{self: "agent-a", checkEvery: time.Hour, sleep: time.Sleep, resumeAfter: 1,
		list: func(context.Context) ([]siblings.Pod, error) {
			if r.dials.Load() == 1 && !running.Load() {
				r.old.in <- work
				for !running.Load() {
					time.Sleep(time.Millisecond)
				}
			}
			return []siblings.Pod{{Name: "agent-a", Created: time.Now(), Running: true, Ready: true}}, nil
		}}
	r.start(t)
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the work", running.Load)
	time.Sleep(60 * time.Millisecond)
	if r.next.heartbeats.Load() != 0 || !isCurrent(r.old) {
		t.Error("the agent opened the new stream while work ran")
	}
	release()
	eventually(t, "the move after the work", func() bool { return isCurrent(r.next) })
}

func TestAPodThatSteppedAsideDoesNotMove(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.start(t)
	displaced.Store(true)
	r.sm.useRenewedTLS(&TLSData{})
	time.Sleep(60 * time.Millisecond)
	if r.dials.Load() != 0 {
		t.Error("the agent dialled after it stepped aside")
	}
}

type logLines struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *logLines) with(part string) (lines []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(l.text.String()) {
		if strings.Contains(line, part) {
			lines = append(lines, line)
		}
	}
	return lines
}

// A task that never ends holds the move for good, so the log must name it. It
// names the kind only, and not at each look.
func TestAHeldMoveSaysWhy(t *testing.T) {
	logs := &logLines{}
	before := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(before) })

	r := newMoveRig(t, newHubStream(true))
	r.sm.moveTiming.firstNote, r.sm.moveTiming.nextNote = 150*time.Millisecond, 300*time.Millisecond
	r.start(t)
	work, running, release := blockingHandler(t)
	work.JsonB64 = "Y29udGVudC1vZi10aGUtdGFzaw=="
	r.old.in <- work
	eventually(t, "the work", running.Load)
	r.sm.useRenewedTLS(&TLSData{})
	const waits = "its move waits"
	time.Sleep(70 * time.Millisecond)
	if n := len(logs.with(waits)); n != 0 {
		t.Errorf("%d lines at once, want none", n)
	}
	eventually(t, "the first line", func() bool { return len(logs.with(waits)) == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := len(logs.with(waits)); n != 1 {
		t.Errorf("%d lines before the pause ended, want 1", n)
	}
	eventually(t, "the second line", func() bool { return len(logs.with(waits)) == 2 })
	for _, line := range logs.with(waits) {
		if !strings.Contains(line, work.Type) || strings.Contains(line, work.JsonB64) {
			t.Errorf("the line must name the kind of the work and not its content: %s", line)
		}
	}
	release()
	eventually(t, "the move after the work", func() bool { return isCurrent(r.next) })
}

// A normal reconnect after the renewal took the new certificate already.
func TestAReconnectAfterTheRenewalNeedsNoMove(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.sm.useRenewedTLS(&TLSData{})
	r.sm.streamTLS = r.sm.currentTLS()
	r.start(t)
	time.Sleep(60 * time.Millisecond)
	if r.dials.Load() != 0 || !isCurrent(r.old) {
		t.Error("the agent moved a stream that has the current certificate")
	}
}

func TestTheEndOfTheNewStreamIsANormalReconnect(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.start(t)
	r.sm.useRenewedTLS(&TLSData{})
	eventually(t, "the new stream", func() bool { return isCurrent(r.next) })
	r.next.fail <- status.Error(codes.Unavailable, "server restarting")
	select {
	case err := <-r.ended:
		if err == nil || !strings.Contains(err.Error(), "server restarting") {
			t.Errorf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the agent did not notice the end of its stream")
	}
	if r.sm.client.(hubClient).stream != r.next || r.sm.streamTLS != r.sm.currentTLS() {
		t.Error("the manager does not hold the new connection")
	}
}
