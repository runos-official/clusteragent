package agentstream

import (
	"sync"
	"testing"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
)

// A reply is dispatched in its own goroutine, so it can arrive while the ended
// stream drains its waiters. It must not write to a waiter that the drain has
// closed: that panics (FCR 3083).
func TestReplyDuringTheDrainDoesNotPanic(t *testing.T) {
	const tag = "00000000-0000-4000-8000-000000000001"
	for i := 0; i < 5000; i++ {
		lt := newLifetime(&fakeBidiStream{})
		waiter := make(chan *l2sec.ToClusterAgent, 1)
		lt.pending.Store(tag, waiter)

		panicked := make(chan any, 1)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			defer func() { panicked <- recover() }()
			<-start
			lt.deliverReply(tag, &l2sec.ToClusterAgent{Tag: tag})
		}()
		go func() {
			defer wg.Done()
			<-start
			lt.drainPending()
		}()
		close(start)
		wg.Wait()

		if p := <-panicked; p != nil {
			t.Fatalf("round %d: the reply panicked: %v", i, p)
		}
		// The waiter always ends: with the reply first, or closed at once.
		if _, ok := <-waiter; ok {
			if _, ok := <-waiter; ok {
				t.Fatalf("round %d: the waiter was not closed", i)
			}
		}
		if n := countPending(lt); n != 0 {
			t.Fatalf("round %d: %d waiters are left after the drain", i, n)
		}
	}
}
