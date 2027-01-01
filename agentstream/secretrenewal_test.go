package agentstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
)

// Two agent pods share one Secret during an update (FCR 4496).

// agentTLS is an agent certificate that started age ago. change edits it before
// ca signs it.
func agentTLS(t *testing.T, ca *mintCA, age time.Duration, change ...func(*x509.Certificate)) *TLSData {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "RunOS L2Sec", Organization: []string{"RUNOS"}},
		DNSNames:     []string{"agent.example.com", "example.com"},
		NotBefore:    time.Now().Add(-age),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},

		ExtraExtensions: agentType(2),
	}
	for _, f := range change {
		f(leaf)
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &TLSData{
		TLSCert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		TLSKey:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		CACert:  ca.pem,
	}
}

// agentType is the extension with the kind of an agent: 1 node, 2 cluster, 3 server.
func agentType(kind byte) []pkix.Extension {
	return []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 99999, 1, 2}, Value: []byte{kind}}}
}

func agentSecret(d *TLSData) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: ClusterAgentTLSSecret, Namespace: Namespace, ResourceVersion: "7"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": d.TLSCert, "tls.key": d.TLSKey, "ca.crt": d.CACert},
	}
}

// requireStored checks that the Secret holds the certificate and the key of want.
func requireStored(t *testing.T, clientset *kubefake.Clientset, want *TLSData) {
	t.Helper()
	got, err := (&K8sClient{clientset: clientset}).GetClusterAgentTLS(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if string(got.TLSCert) != string(want.TLSCert) || string(got.TLSKey) != string(want.TLSKey) {
		t.Error("the Secret holds another certificate")
	}
}

// podWith is an agent pod that holds tlsData beside a Secret with inSecret.
func podWith(t *testing.T, ca *mintCA, tlsData, inSecret *TLSData) (*streamManager, *fakeMintNodeward, *kubefake.Clientset) {
	t.Helper()
	resetHandoverState(t)
	fake := &fakeMintNodeward{t: t, ca: ca, presented: leafDER(t, tlsData), mode: "csr"}
	client := &lossyClient{NodewardClient: startFakeMint(t, fake)}
	clientset := kubefake.NewSimpleClientset(agentSecret(inSecret))
	return &streamManager{
		clusterAgentTLS: tlsData,
		renewed:         make(chan struct{}, 1),
		k8s:             &K8sClient{clientset: clientset},
		dialRenewal:     func(context.Context) (l2sec.NodewardClient, func(), error) { return client, func() {}, nil },
	}, fake, clientset
}

// The old pod renewed after this pod read the Secret. The server refuses the
// certificate of this pod soon, also for a renewal, so it takes the new one.
func TestARenewalTakesTheNewerCertificateOfTheSecret(t *testing.T) {
	ca := newMintCA(t)
	newer := agentTLS(t, ca, time.Minute)
	sm, fake, _ := podWith(t, ca, agentTLS(t, ca, time.Hour), newer)
	if err := sm.renewCert(); err != nil {
		t.Fatal(err)
	}
	if n := fake.callCount(); n != 0 {
		t.Errorf("%d renewals at the server, want none", n)
	}
	if string(sm.currentTLS().TLSCert) != string(newer.TLSCert) {
		t.Error("the pod does not use the newer certificate")
	}
	if len(sm.renewed) != 1 {
		t.Error("the open stream gets no signal to move")
	}
}

func TestALateWriteKeepsTheNewerCertificateInTheSecret(t *testing.T) {
	ca := newMintCA(t)
	newer := agentTLS(t, ca, time.Minute)
	own := agentTLS(t, ca, time.Hour)
	sm, _, clientset := podWith(t, ca, own, newer)
	sm.unsavedTLS = own
	if err := sm.renewCert(); err != nil {
		t.Fatal(err)
	}
	requireStored(t, clientset, newer)
	if sm.unsavedTLS != nil {
		t.Error("the pod still wants to write its older certificate")
	}
}

// The write to the Secret fails, and then a newer pod takes over. No other pod
// has the renewed certificate, and the one before it ends soon.
func TestAPodThatSteppedAsideStillStoresItsRenewedCertificate(t *testing.T) {
	ca := newMintCA(t)
	before := agentTLS(t, ca, time.Hour)
	sm, fake, clientset := podWith(t, ca, before, before)
	var writes atomic.Int32
	clientset.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if writes.Add(1) > 3 {
			return false, nil, nil
		}
		displaced.Store(true)
		return true, nil, errors.New("the API server is not available")
	})
	m := runMonitor(t, sm) // the certificate ends in a day, so it renews at once
	eventually(t, "the renewed certificate in the Secret", func() bool {
		got, err := sm.k8s.GetClusterAgentTLS(context.Background())
		return err == nil && string(got.TLSCert) != string(before.TLSCert)
	})
	m.signals <- nil // taken only after the write ended
	requireStored(t, clientset, sm.currentTLS())
	if n := fake.callCount(); n != 1 {
		t.Errorf("%d renewals at the server, want 1", n)
	}
}

// A certificate read again from the Secret is another object with the same content.
func TestTheSameCertificateStartsNoMove(t *testing.T) {
	r := newMoveRig(t, newHubStream(true))
	r.start(t)
	r.sm.useRenewedTLS(&TLSData{TLSCert: append([]byte(nil), r.sm.currentTLS().TLSCert...)})
	time.Sleep(60 * time.Millisecond)
	if r.dials.Load() != 0 || !isCurrent(r.old) {
		t.Error("the stream moved to the certificate that it has already")
	}
}
