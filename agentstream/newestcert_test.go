package agentstream

import (
	"context"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
	"google.golang.org/grpc"
)

func TestOnlyACertificateThatFollowsThePresentOneIsTaken(t *testing.T) {
	ca, foreign := newMintCA(t), makeMintCA(t, "Test L2 CA")
	held := agentTLS(t, ca, time.Hour)
	good := agentTLS(t, ca, time.Minute)
	for _, tc := range []struct {
		name  string
		found *TLSData
		why   string // "" means taken
	}{
		{"newer", good, ""},
		{"older", agentTLS(t, ca, 2*time.Hour), "not newer"},
		{"as old", agentTLS(t, ca, 0, func(c *x509.Certificate) { c.NotBefore = held.issued() }), "not newer"},
		{"expired", agentTLS(t, ca, time.Minute, func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Second) }), "expired"},
		// As checkMintedCertificate: a pod whose clock is behind takes it.
		{"not valid yet", agentTLS(t, ca, -time.Hour), ""},
		{"of a node agent", agentTLS(t, ca, time.Minute, func(c *x509.Certificate) { c.ExtraExtensions = agentType(1) }), "not for a cluster agent"},
		{"without a type", agentTLS(t, ca, time.Minute, func(c *x509.Certificate) { c.ExtraExtensions = nil }), "not for a cluster agent"},
		{"another CA, which is beside it", agentTLS(t, foreign, time.Minute), "did not sign"},
		{"the key of another certificate", &TLSData{TLSCert: good.TLSCert, TLSKey: held.TLSKey, CACert: ca.pem}, "key does not fit"},
		{"no key", &TLSData{TLSCert: good.TLSCert, CACert: ca.pem}, "key does not fit"},
		{"not for a client", agentTLS(t, ca, time.Minute, func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth} }), "did not sign"},
		{"another subject", agentTLS(t, ca, time.Minute, func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "other"} }), "another subject"},
		{"other DNS names", agentTLS(t, ca, time.Minute, func(c *x509.Certificate) { c.DNSNames = []string{"other.example.com"} }), "other DNS names"},
		{"two certificates", &TLSData{TLSCert: append(append([]byte(nil), good.TLSCert...), held.TLSCert...), TLSKey: good.TLSKey}, "more than one"},
		{"no certificate", &TLSData{TLSCert: []byte("x"), TLSKey: good.TLSKey}, "can not be read"},
		{"an empty Secret", &TLSData{}, "can not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLog(t)
			sm := &streamManager{clusterAgentTLS: held, renewed: make(chan struct{}, 1)}
			taken := sm.takeNewer(tc.found)
			if taken != (tc.why == "") || sameCert(sm.currentTLS(), held) == taken || (len(sm.renewed) == 1) != taken {
				t.Errorf("taken = %v, signal = %d", taken, len(sm.renewed))
			}
			if !strings.Contains(logs.String(), tc.why) {
				t.Errorf("the log does not say why: %s", logs.String())
			}
			assertNoKeyMaterialLogged(t, logs.String())
			if strings.Contains(logs.String(), "example.com") {
				t.Error("the log holds a name of the certificate")
			}
		})
	}
}

// The CA beside a newer certificate is not trusted, also when this pod takes the
// certificate.
func TestTheCAOfTheSecretIsNeverTaken(t *testing.T) {
	ca := newMintCA(t)
	sm := &streamManager{clusterAgentTLS: agentTLS(t, ca, time.Hour)}
	found := agentTLS(t, ca, time.Minute)
	found.CACert = makeMintCA(t, "other").pem
	if !sm.takeNewer(found) {
		t.Fatal("the newer certificate is not taken")
	}
	if string(sm.currentTLS().CACert) != string(ca.pem) {
		t.Error("the pod trusts the CA of the Secret")
	}
}

func TestACertificateThatThisPodReplacedIsNotTakenBack(t *testing.T) {
	ca := newMintCA(t)
	had := agentTLS(t, ca, time.Minute)
	sm := &streamManager{clusterAgentTLS: had}
	sm.setTLS(agentTLS(t, ca, time.Hour)) // a server clock that went back
	if sm.takeNewer(had) {
		t.Error("the pod went back to a certificate that it replaced")
	}
}

// A renewal that ends after a look found a newer certificate does not put the older one back.
func TestALateRenewalDoesNotReplaceANewerCertificate(t *testing.T) {
	ca := newMintCA(t)
	newer := agentTLS(t, ca, time.Minute)
	sm := &streamManager{clusterAgentTLS: newer}
	sm.useRenewedTLS(agentTLS(t, ca, time.Hour))
	if sm.currentTLS() != newer {
		t.Error("the pod went back to an older certificate")
	}
}

// dialsOf records the certificates that sm dials with.
func dialsOf(sm *streamManager) *[]*TLSData {
	var dials []*TLSData
	sm.dialStream = func(_ context.Context, tlsData *TLSData) (l2sec.NodewardClient, *grpc.ClientConn, error) {
		dials = append(dials, tlsData)
		return nil, nil, nil
	}
	return &dials
}

func TestEachNewConnectionLooksFirst(t *testing.T) {
	ca := newMintCA(t)
	for _, aside := range []bool{false, true} {
		newer := agentTLS(t, ca, time.Minute)
		sm, _, _ := podWith(t, ca, agentTLS(t, ca, time.Hour), newer)
		dials := dialsOf(sm)
		ends := 0
		sm.reconnectLoop(reconnectDeps{
			establish: func() error {
				if ends++; ends > 1 {
					return nil
				}
				return errors.New("gone")
			},
			connect: sm.connect,
			sleep:   func(time.Duration) {}, now: time.Now, backoff: newReconnectBackoff(nil),
			stepAside: func(error) bool { return aside }, waitAside: func() {},
		})
		if len(*dials) != 1 || !sameCert((*dials)[0], newer) || !sameCert(sm.streamTLS, newer) {
			t.Errorf("stepped aside %v: the new connection does not use the newer certificate", aside)
		}
	}
}

func TestAnUnreadableSecretKeepsThePresentCertificate(t *testing.T) {
	ca := newMintCA(t)
	held := agentTLS(t, ca, time.Hour)
	sm, _, clientset := podWith(t, ca, held, agentTLS(t, ca, time.Minute))
	clientset.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the API server is not available")
	})
	dials := dialsOf(sm)
	if _, _, err := sm.connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*dials) != 1 || (*dials)[0] != held {
		t.Error("the connection does not use the present certificate")
	}
}

// The whole case: the new pod is connected with the certificate that it read at its
// start, and the old pod renews after that. The new pod finds the new certificate
// and moves its open stream, without an end of the stream.
func TestTheStreamMovesToTheCertificateThatTheOldPodRenewed(t *testing.T) {
	ca := newMintCA(t)
	// The fake server makes certificates without DNS names.
	before := agentTLS(t, ca, time.Hour, func(c *x509.Certificate) { c.DNSNames = nil })
	old, _, clientset := podWith(t, ca, before, before)
	r := newMoveRig(t, newHubStream(true))
	r.sm.k8s = old.k8s
	r.sm.clusterAgentTLS, r.sm.streamTLS = before, before
	r.start(t)
	if r.sm.lookForNewer() {
		t.Fatal("the pod took a certificate before there was one")
	}

	if err := old.renewCert(); err != nil {
		t.Fatal(err)
	}
	requireStored(t, clientset, old.currentTLS())
	ticks := make(chan time.Time)
	go r.sm.lookAfterStart(t.Context(), ticks)
	ticks <- time.Now()
	eventually(t, "the new stream", func() bool { return isCurrent(r.next) })
	if !sameCert(r.sm.currentTLS(), old.currentTLS()) {
		t.Error("the new pod uses another certificate")
	}
	r.requireStillUp(t)
}

func TestTheLooksAfterTheStartEnd(t *testing.T) {
	ca := newMintCA(t)
	held := agentTLS(t, ca, time.Hour)
	sm, _, clientset := podWith(t, ca, held, held)
	ticks := make(chan time.Time, certLooks+5)
	for range cap(ticks) {
		ticks <- time.Now()
	}
	sm.lookAfterStart(context.Background(), ticks)
	if n := len(clientset.Actions()); n != certLooks {
		t.Errorf("%d looks, want %d", n, certLooks)
	}
}

// Both pods renewed. The older certificate is written second, between the read and
// the write of the other pod, and the other way round.
func TestTwoPodsThatWriteAtOnce(t *testing.T) {
	ca := newMintCA(t)
	before, first, second := agentTLS(t, ca, time.Hour), agentTLS(t, ca, 2*time.Minute), agentTLS(t, ca, time.Minute)
	for name, tc := range map[string]struct{ mine, other *TLSData }{
		"the other one is newer": {first, second},
		"the other one is older": {second, first},
	} {
		t.Run(name, func(t *testing.T) {
			sm, _, clientset := podWith(t, ca, before, before)
			sm.useRenewedTLS(tc.mine)
			sm.unsavedTLS = tc.mine
			var writes atomic.Int32
			clientset.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if writes.Add(1) > 1 {
					return false, nil, nil
				}
				if rv := a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).ResourceVersion; rv != "7" {
					t.Errorf("the write names the version %q, not the one that was read", rv)
				}
				there := agentSecret(tc.other)
				if err := clientset.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), there, Namespace); err != nil {
					t.Error(err)
				}
				return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, ClusterAgentTLSSecret, errors.New("changed"))
			})
			if err := sm.storeRenewed(context.Background()); err != nil {
				t.Fatal(err)
			}
			requireStored(t, clientset, second)
			if !sameCert(sm.currentTLS(), second) || sm.unsaved() != nil {
				t.Error("the pod does not end with the newest certificate")
			}
		})
	}
}

// A newer certificate that this pod can not use stays in the Secret, and the pod
// keeps its own one and goes on trying.
func TestANewerForeignCertificateIsNeitherTakenNorOverwritten(t *testing.T) {
	ca := newMintCA(t)
	foreign, own := agentTLS(t, makeMintCA(t, "other"), time.Minute), agentTLS(t, ca, time.Hour)
	sm, _, clientset := podWith(t, ca, own, foreign)
	sm.unsavedTLS = own
	if err := sm.storeRenewed(context.Background()); err == nil {
		t.Error("no error")
	}
	requireStored(t, clientset, foreign)
	if sm.unsaved() != own || sm.currentTLS() != own {
		t.Error("the pod lost its own certificate")
	}
}

// A Secret that no pod can load takes the renewed one, as before: the next start of a
// pod would end on it. That is so also for a newer certificate with a wrong key.
func TestAnUnusableSecretIsWrittenOver(t *testing.T) {
	ca := newMintCA(t)
	own := agentTLS(t, ca, time.Hour)
	newer := agentTLS(t, ca, time.Minute)
	for _, there := range []*TLSData{{}, {TLSCert: []byte("x"), TLSKey: []byte("y")}, {TLSCert: own.TLSCert, TLSKey: []byte("y")},
		{TLSCert: newer.TLSCert, TLSKey: own.TLSKey, CACert: ca.pem}} {
		sm, _, clientset := podWith(t, ca, own, there)
		sm.unsavedTLS = own
		if err := sm.storeRenewed(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireStored(t, clientset, own)
	}
}

func TestTheEndOfTheProcessStoresARenewalFirst(t *testing.T) {
	ca := newMintCA(t)
	before := agentTLS(t, ca, time.Hour)
	own := agentTLS(t, ca, time.Minute)

	t.Run("a write that fails for a moment", func(t *testing.T) {
		sm, _, clientset := podWith(t, ca, own, before)
		sm.unsavedTLS = own
		var writes atomic.Int32
		clientset.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			return writes.Add(1) < 4, nil, errors.New("the API server is not available")
		})
		sm.finishRenewal(5*time.Second, time.Millisecond)
		requireStored(t, clientset, own)
	})
	t.Run("a renewal that runs", func(t *testing.T) {
		sm, _, clientset := podWith(t, ca, before, before)
		dial, started, answer := sm.dialRenewal, make(chan struct{}), make(chan struct{})
		sm.dialRenewal = func(ctx context.Context) (l2sec.NodewardClient, func(), error) {
			close(started)
			<-answer
			return dial(ctx)
		}
		go func() { _ = sm.renewCert() }()
		<-started
		ended := make(chan struct{})
		go func() { sm.finishRenewal(5*time.Second, time.Millisecond); close(ended) }()
		select {
		case <-ended:
			t.Error("the process ends during a renewal")
		case <-time.After(50 * time.Millisecond):
		}
		close(answer)
		<-ended
		requireStored(t, clientset, sm.currentTLS())
		if sameCert(sm.currentTLS(), before) {
			t.Error("no renewal")
		}
	})
	t.Run("nothing to store", func(t *testing.T) {
		sm, _, clientset := podWith(t, ca, before, before)
		sm.finishRenewal(time.Hour, time.Hour)
		if n := len(clientset.Actions()); n != 0 {
			t.Errorf("%d calls to the API server, want none", n)
		}
	})
	t.Run("an API server that stays away", func(t *testing.T) {
		sm, _, clientset := podWith(t, ca, own, before)
		sm.unsavedTLS = own
		clientset.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("the API server is not available")
		})
		started := time.Now()
		sm.finishRenewal(50*time.Millisecond, time.Millisecond)
		if time.Since(started) > 2*time.Second {
			t.Error("the process does not end")
		}
	})
}
