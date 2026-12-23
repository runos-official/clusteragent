package agentstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
)

// lossyClient loses the answer of the first n renewals: Nodeward handled them,
// and the agent gets a broken connection.
type lossyClient struct {
	l2sec.NodewardClient
	lose int
}

func (c *lossyClient) RegenerateCertificate(ctx context.Context, in *l2sec.RegenerateCertificateRequest, opts ...grpc.CallOption) (*l2sec.RegenerateCertificateResponse, error) {
	res, err := c.NodewardClient.RegenerateCertificate(ctx, in, opts...)
	if err == nil && c.lose > 0 {
		c.lose--
		return nil, status.Error(codes.Unavailable, "error reading from server: EOF")
	}
	return res, err
}

// testMonitor runs the certificate monitor. Each wait for a retry comes out of
// waits, and the retry starts at once.
type testMonitor struct {
	daily   chan time.Time
	signals chan os.Signal
	waits   chan time.Duration
}

func runMonitor(t *testing.T, sm *streamManager) *testMonitor {
	t.Helper()
	m := &testMonitor{daily: make(chan time.Time), signals: make(chan os.Signal), waits: make(chan time.Duration, 100)}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		sm.monitorCert(ctx, m.daily, m.signals, func(d time.Duration) <-chan time.Time {
			now := make(chan time.Time, 1)
			select {
			case m.waits <- d:
				now <- time.Now()
			default: // far more tries than any test expects
			}
			return now
		})
	}()
	t.Cleanup(func() { cancel(); <-ended })
	return m
}

func renewingManager(t *testing.T, lose int) (*streamManager, *fakeMintNodeward, *kubefake.Clientset) {
	t.Helper()
	resetHandoverState(t)
	ca := newMintCA(t)
	presented := presentedECDSA(t, ca)
	key, err := tls.X509KeyPair(presented.TLSCert, presented.TLSKey)
	if err != nil {
		t.Fatal(err)
	}
	presented.TLSCert = ca.issue(t, key.PrivateKey.(*ecdsa.PrivateKey).Public(), leafOpts{notAfter: time.Now().Add(24 * time.Hour)})
	presented.CACert = nil // so a test can tell the old certificate from a new one
	fake := &fakeMintNodeward{t: t, ca: ca, presented: leafDER(t, presented), mode: "csr"}
	client := &lossyClient{NodewardClient: startFakeMint(t, fake), lose: lose}
	clientset := kubefake.NewSimpleClientset()
	return &streamManager{
		clusterAgentTLS: presented,
		k8s:             &K8sClient{clientset: clientset},
		dialRenewal:     func(context.Context) (l2sec.NodewardClient, func(), error) { return client, func() {}, nil },
	}, fake, clientset
}

// storedCertificate waits for the certificate in the Secret and checks that it
// is one that Nodeward made for the key beside it.
func storedCertificate(t *testing.T, sm *streamManager, fake *fakeMintNodeward) {
	t.Helper()
	var stored *TLSData
	eventually(t, "a renewed certificate in the Secret", func() bool {
		var err error
		stored, err = sm.k8s.GetClusterAgentTLS(context.Background())
		return err == nil && stored != nil && len(stored.TLSCert) > 0
	})
	if err := validateTLSData(stored); err != nil {
		t.Errorf("the stored certificate does not fit its key: %v", err)
	}
	if string(stored.CACert) != string(fake.ca.pem) {
		t.Error("the stored certificate is not from Nodeward")
	}
}

func (s *fakeMintNodeward) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// The answer of the renewal is lost. The old certificate is valid for 5 more
// minutes, and the agent has a new one before that without help (FCR 3917).
func TestLostRenewalAnswerIsAskedAgainInTime(t *testing.T) {
	sm, fake, _ := renewingManager(t, 1)
	m := runMonitor(t, sm)
	storedCertificate(t, sm, fake)
	if got := fake.callCount(); got != 2 {
		t.Errorf("%d renewals, want the lost one and one more", got)
	}
	if wait := <-m.waits; wait < 20*time.Second || wait > 30*time.Second {
		t.Errorf("the second renewal waits %s, want about 30 s", wait)
	}
}

// The Secret can not be written for a moment. The agent holds the new
// certificate, so it stores that one and asks for no other.
func TestRenewedCertificateIsStoredLaterWithoutASecondRequest(t *testing.T) {
	sm, fake, clientset := renewingManager(t, 0)
	var mu sync.Mutex
	failures := 12
	clientset.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if failures > 0 {
			failures--
			if string(sm.clusterAgentTLS.CACert) != string(fake.ca.pem) {
				t.Error("the next connection would still use the old certificate")
			}
			return true, nil, errors.New("the API server is not available")
		}
		return false, nil, nil
	})
	m := runMonitor(t, sm)
	storedCertificate(t, sm, fake)
	if got := fake.callCount(); got != 1 {
		t.Errorf("%d renewals, want 1", got)
	}
	// A restart of the pod loses the certificate, so the waits do not grow.
	if got := len(m.waits); got != 12 {
		t.Errorf("%d waits, want 12", got)
	}
	for len(m.waits) > 0 {
		if wait := <-m.waits; wait < 30*time.Second || wait > time.Minute {
			t.Errorf("the next write waits %s, want 30 s to 1 min", wait)
		}
	}
}

// A clear refusal is not repeated: the next try is the daily check. That check
// and the signal still work after it.
func TestClearRefusalWaitsForTheDailyCheck(t *testing.T) {
	resetHandoverState(t)
	tries := make(chan struct{}, 100)
	sm := &streamManager{clusterAgentTLS: expiringTLS(t), renew: func() error {
		select {
		case tries <- struct{}{}:
		default:
		}
		return fmt.Errorf("RegenerateCertificate RPC failed: %w", status.Error(codes.Unauthenticated, "certificate has been revoked"))
	}}
	m := runMonitor(t, sm)
	m.daily <- time.Now()
	m.signals <- syscall.SIGUSR1
	m.daily <- time.Now() // taken only after the signal was handled
	eventually(t, "four tries", func() bool { return len(tries) >= 4 })
	if len(tries) != 4 {
		t.Errorf("%d renewals, want 4: at the start, at two checks and at the signal", len(tries))
	}
	if len(m.waits) != 0 {
		t.Errorf("a clear refusal is tried again after %s", <-m.waits)
	}
}

// A pod that stepped aside does not go on with an open renewal.
func TestOpenRenewalEndsWhenThePodStepsAside(t *testing.T) {
	resetHandoverState(t)
	tries := 0
	sm := &streamManager{clusterAgentTLS: expiringTLS(t), renew: func() error {
		tries++
		displaced.Store(true)
		return status.Error(codes.Unavailable, "gone")
	}}
	m := runMonitor(t, sm)
	for range 30 {
		m.daily <- time.Now() // each one also lets a waiting retry start
	}
	if tries != 1 {
		t.Errorf("%d renewals, want 1", tries)
	}
}

func TestClearRefusal(t *testing.T) {
	wrap := func(c codes.Code, text string) error {
		return fmt.Errorf("RegenerateCertificate RPC failed: %w", status.Error(c, text))
	}
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{wrap(codes.Unauthenticated, "certificate has been revoked"), true},
		{wrap(codes.FailedPrecondition, "certificate was already regenerated; x"), true},
		{wrap(codes.FailedPrecondition, "certificate is not inside its renewal window; x"), true},
		{wrap(codes.InvalidArgument, "invalid certificate signing request: x"), true},
		{wrap(codes.PermissionDenied, "mint proof signature does not verify"), true},
		{wrap(codes.PermissionDenied, "mint proof nonce was already used"), false},
		{wrap(codes.Unavailable, "error reading from server: EOF"), false},
		{wrap(codes.DeadlineExceeded, "context deadline exceeded"), false},
		{wrap(codes.Internal, "failed to generate certificate"), false},
		{wrap(codes.ResourceExhausted, "busy"), false},
		{errors.New("failed to connect: context deadline exceeded"), false},
		{context.DeadlineExceeded, false},
	} {
		if got := clearRefusal(tc.err); got != tc.want {
			t.Errorf("clearRefusal(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// Two more requests start inside the 5 minutes, also when each one takes its
// whole minute. After that the waits grow to an hour.
func TestRenewalRetryWaits(t *testing.T) {
	const request = time.Minute
	for range 100 {
		if third := request + renewalRetryWait(0) + request + renewalRetryWait(1); third > 4*time.Minute {
			t.Fatalf("the third request starts after %s", third)
		}
	}
	for n := range 100 {
		wait := renewalRetryWait(n)
		if wait < 20*time.Second || wait > time.Hour {
			t.Fatalf("wait %d = %s", n, wait)
		}
		if n >= 7 && wait < 45*time.Minute {
			t.Errorf("wait %d = %s, want about an hour", n, wait)
		}
	}
}
