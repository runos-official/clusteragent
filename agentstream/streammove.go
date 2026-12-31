package agentstream

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
	"github.com/runos-official/clusteragent/siblings"
	"google.golang.org/grpc"
)

/*
The move of the control stream to a renewed certificate (FCR 3263).

The server checks a certificate when a stream opens. So a renewal left the open stream on the old
certificate until something else ended it, and the server counted it as a stream past its
certificate.

The new stream comes before the old one goes. The agent dials with the new certificate, opens a
second stream, and uses it only after a message arrived on it: the server checks the certificate in
the stream handler, so a dial and an open stream prove nothing. Until then the old stream stays the
current one, and a certificate that is refused costs nothing. The old stream works on, because it
was checked when it opened.

nodehub retires the old stream when it accepts the new one. It sends no more instructions there and
answers no more requests, but takes replies for NODEHUB_REPLACED_GRACE (60 s). A nodeward without
nodehub in front has no such time and closes the old stream at once. So the move waits for a moment
without work: that wait is the main protection, and the 60 s cover what starts in the last moment.

One case costs a reconnect: nodehub accepts the new stream, retires the old one, and then ends the
new one before its first message. The old stream is still the current one here, but gets nothing any
more. Its next three heartbeats fail and the normal reconnect runs, after about 45 seconds.

One case costs a request: a request of the agent that starts on the old stream after nodehub accepted
the new one gets no answer, and ends with an error at the switch. That is one round trip, at worst the
limit for the first message.

A move is never forced. While something holds it, the old stream works, and the log says what holds it
after 10 minutes and then each hour.

The goroutine of the reconnect loop does the move. The certificate monitor only signals it.
*/
type moveTiming struct {
	// spread is the longest random wait before a move, so that many renewals
	// do not make as many dials in one moment.
	spread time.Duration
	// busy is the wait until the next look while work runs or another agent
	// pod may hold the connection.
	busy time.Duration
	// firstNote is when a move that waits says why in the log, and nextNote
	// the time between two such lines.
	firstNote, nextNote time.Duration
	// proof is how long the new stream may take to its first message.
	proof time.Duration
	// oldWork is how long the replaced stream waits for the replies of its
	// work. With flush it is shorter than the grace of nodehub.
	oldWork time.Duration
	// quiet is how long the replaced stream stays live without work. An upload
	// that got its permit just before the move checks that stream again before
	// it writes, and a refusal there comes after its token was used.
	quiet time.Duration
	// flush is the time between CloseSend and the cancel of the replaced
	// stream. A Send returns before its bytes have left.
	flush time.Duration
}

var defaultMoveTiming = moveTiming{
	spread: time.Minute, busy: 5 * time.Second, firstNote: 10 * time.Minute, nextNote: time.Hour,
	proof: 30 * time.Second, oldWork: 50 * time.Second, quiet: 5 * time.Second, flush: 5 * time.Second,
}

func (sm *streamManager) moveTimes() moveTiming {
	if sm.moveTiming != nil {
		return *sm.moveTiming
	}
	return defaultMoveTiming
}

// currentTLS is the certificate for the next dial.
func (sm *streamManager) currentTLS() *TLSData {
	sm.tlsMu.Lock()
	defer sm.tlsMu.Unlock()
	return sm.clusterAgentTLS
}

// useRenewedTLS makes tlsData the certificate for the next dial and asks the
// reconnect goroutine to move the open stream to it.
func (sm *streamManager) useRenewedTLS(tlsData *TLSData) {
	sm.tlsMu.Lock()
	sm.clusterAgentTLS = tlsData
	sm.tlsMu.Unlock()
	select {
	case sm.renewed <- struct{}{}:
	default: // a signal waits already, or a test runs no stream
	}
}

// The states of a stream that must prove itself first.
const (
	streamUnproven int32 = iota
	streamProven
	streamGivenUp
)

// controlStream is one running control stream.
type controlStream struct {
	lt     *Lifetime
	ctx    context.Context
	cancel context.CancelFunc
	// done gets the error that ended the stream, after ctx is cancelled.
	done   chan error
	state  atomic.Int32
	proven chan struct{}
}

// startStream opens a stream on client and runs it. With prove false it is the
// current stream at once. With prove true it sends a heartbeat at once and
// becomes the current stream at the first message that arrives.
func (sm *streamManager) startStream(client l2sec.NodewardClient, prove bool) (*controlStream, error) {
	// Each stream gets its own context. Cancelling it on the way out stops
	// this stream's heartbeat and ends a Recv still blocked on it, so a
	// dropped stream leaves no goroutine behind (FPL315).
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := client.ClusterAgentStream(ctx)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("failed to create stream: %w", err)
	}
	if sm.handover != nil {
		go sm.handover.watch(ctx, cancel)
	}
	s := &controlStream{lt: newLifetime(stream), ctx: ctx, cancel: cancel, done: make(chan error, 1), proven: make(chan struct{})}
	var first func() bool
	if prove {
		first = s.takeOver
	}
	go func() {
		err := sm.runStream(ctx, s.lt, first, nil)
		cancel()
		s.done <- err
	}()
	return s, nil
}

// takeOver makes s the current stream. It runs in the receive loop of s before
// the first message is dispatched, because a scoped deployment instruction is
// dropped in silence on a stream that is not the current one. It returns false
// when the move gave this stream up.
func (s *controlStream) takeOver() bool {
	if !s.state.CompareAndSwap(streamUnproven, streamProven) {
		return false
	}
	old := currentLifetime.Load()
	old.retire() // before the change, so old serves its work at every moment
	currentLifetime.Store(s.lt)
	close(s.proven)
	return true
}

// superviseStream returns the error that ended the current stream. On the way
// it moves to a new stream when the certificate was renewed. The end of a
// stream that is not the current one starts nothing, whatever its reason.
func (sm *streamManager) superviseStream(cur *controlStream) error {
	var due <-chan time.Time
	if sm.streamTLS != sm.currentTLS() {
		due = time.After(fullJitter(sm.moveTimes().spread, nil))
	}
	refusals := 0
	var heldSince, noteAt time.Time // zero while nothing holds the move
	held := func(why string) {
		now := time.Now()
		if heldSince.IsZero() {
			heldSince, noteAt = now, now.Add(sm.moveTimes().firstNote)
		}
		if !now.Before(noteAt) {
			noteAt = now.Add(sm.moveTimes().nextNote)
			log.Printf("Cert monitor: the control stream still uses the old certificate; its move waits for %s now, because %s",
				now.Sub(heldSince).Round(time.Second), why)
		}
		due = time.After(sm.moveTimes().busy)
	}
	for {
		select {
		case err := <-cur.done:
			return err
		case <-sm.renewed:
			refusals, heldSince = 0, time.Time{}
			due = time.After(fullJitter(sm.moveTimes().spread, nil))
		case <-due:
			due = nil
			tlsData := sm.currentTLS()
			if sm.streamTLS == tlsData {
				continue // a normal reconnect took the new certificate already
			}
			if why := sm.mayNotMove(cur); why != "" {
				held(why)
				continue
			}
			next, why, err := sm.moveStream(cur, tlsData)
			switch {
			case next != nil:
				cur, refusals, heldSince = next, 0, time.Time{}
				log.Println("Cert monitor: the control stream uses the renewed certificate now")
			case why != "":
				held(why)
			default:
				heldSince = time.Time{}
				wait := renewalRetryWait(refusals)
				refusals++
				log.Printf("Cert monitor: the control stream could not move to the renewed certificate and stays on the old one: %v; trying again in %s",
					err, wait.Round(time.Second))
				due = time.After(wait)
			}
		}
	}
}

func workHolds(cur *controlStream) string {
	if kinds := cur.lt.work.running(); len(kinds) > 0 {
		return "this work runs: " + strings.Join(kinds, ", ")
	}
	return ""
}

// mayNotMove says why the stream can not move now, or "".
func (sm *streamManager) mayNotMove(cur *controlStream) string {
	if why := workHolds(cur); why != "" {
		return why
	}
	if Displaced() {
		return "this pod stepped aside"
	}
	if sm.handover == nil {
		return ""
	}
	// This pod learns up to 10 s late that a newer pod took over. Its move
	// would take the connection back, so it looks first. replaced true: a
	// newer pod that runs is enough, it may not be Ready yet.
	pods, err := sm.handover.pods()
	if err != nil {
		return "the agent pods can not be read"
	}
	if _, newer := siblings.NewerHolder(sm.handover.self, pods, true); newer {
		return "a newer agent pod runs"
	}
	return ""
}

// moveStream opens a stream with tlsData beside cur and returns it once it is
// the current one. cur then ends by itself when its work is done. held says
// what came up during the dial that forbids the move, or is "".
func (sm *streamManager) moveStream(cur *controlStream, tlsData *TLSData) (next *controlStream, held string, err error) {
	// The end of cur ends the dial, so the normal reconnect does not wait.
	dialCtx, cancelDial := context.WithTimeout(cur.ctx, bootstrapConnectTimeout)
	defer cancelDial()
	dial := sm.dialStream
	if dial == nil {
		dial = func(ctx context.Context, tlsData *TLSData) (l2sec.NodewardClient, *grpc.ClientConn, error) {
			return ConnectToServer(tlsData, sm.serverHost, ctx)
		}
	}
	client, conn, err := dial(dialCtx, tlsData)
	if err != nil {
		return nil, "", err
	}
	held = sm.mayNotMove(cur)
	if held == "" {
		held = workHolds(cur) // work can start while the pods are read
	}
	if held != "" {
		closeConn(conn)
		return nil, held, nil
	}
	next, err = sm.startStream(client, true)
	if err != nil {
		closeConn(conn)
		return nil, "", err
	}

	// The end of cur does not end this wait: a nodeward without nodehub closes
	// it as soon as it accepts the new stream.
	ended := false
	select {
	case <-next.proven:
	case err = <-next.done:
		ended = true
	case <-time.After(sm.moveTimes().proof):
		err = fmt.Errorf("no message arrived in %s", sm.moveTimes().proof)
	}
	if next.state.CompareAndSwap(streamUnproven, streamGivenUp) {
		next.cancel()
		closeConn(conn)
		return nil, "", err
	}
	if ended {
		// It proved itself and ended in the same moment: the caller reads the
		// end of the current stream from done.
		next.done <- err
	}

	go cur.finish(sm.moveTimes(), sm.conn)
	sm.client, sm.conn, sm.streamTLS = client, conn, tlsData
	return next, "", nil
}

// finish ends a replaced stream after the replies of its work.
func (s *controlStream) finish(times moveTiming, conn *grpc.ClientConn) {
	defer closeConn(conn)
	defer s.cancel()
	started := time.Now()
	lastWork := started
	for s.ctx.Err() == nil && time.Since(started) < times.oldWork {
		if len(s.lt.work.running()) > 0 {
			lastWork = time.Now()
		} else if time.Since(lastWork) >= times.quiet {
			break
		}
		time.Sleep(min(times.flush, 100*time.Millisecond))
	}
	if kinds := s.lt.work.running(); len(kinds) > 0 {
		log.Printf("Closing the replaced control stream while this work still runs, so its replies can not be delivered: %s", strings.Join(kinds, ", "))
	}
	s.lt.end()
	// CloseSend may wait behind a Send that hangs, so the cancel does not wait
	// for it.
	go s.lt.closeSend()
	select {
	case <-s.ctx.Done():
	case <-time.After(times.flush):
	}
}

func closeConn(conn *grpc.ClientConn) {
	if conn != nil {
		_ = conn.Close()
	}
}
