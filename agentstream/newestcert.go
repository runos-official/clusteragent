package agentstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"
)

/*
The agent pod uses the newest certificate of its cluster (FCR 4496).

Two agent pods run beside each other during an update, and both use the Secret cluster-agent-tls. The
old pod can renew in the seconds before it knows that it was replaced. The server ends the certificate
before that one after a few minutes. So a pod that read the Secret only at its start kept a certificate
that the server refuses at the next connection.

A pod looks into the Secret before each connection, before each renewal, and each minute for a while
after its start. It takes only a certificate that follows its own one (checkNewer), and keeps what it
has in every other case: a look never costs a connection.
*/

const (
	certLookEvery   = time.Minute
	certLooks       = 10
	certLookTimeout = 5 * time.Second
)

// Nodeward writes the kind of an agent into its certificate (uc/cert/version.go).
// Nothing else tells the certificates of one account apart: a node agent has the
// same subject and the same DNS names.
var certTypeOID = append(slices.Clone(runosOIDArc), 1, 2)

const certTypeClusterAgent = 2

func isClusterAgent(cert *x509.Certificate) bool {
	for _, ext := range cert.Extensions {
		if ext.Id.Equal(certTypeOID) {
			return bytes.Equal(ext.Value, []byte{certTypeClusterAgent})
		}
	}
	return false
}

// leaf is the certificate that d presents, or nil when there is none to read.
func (d *TLSData) leaf() *x509.Certificate {
	if d == nil {
		return nil
	}
	block, _ := pem.Decode(d.TLSCert)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return cert
}

// issued is the start of the certificate, or the zero time when it can not be read.
func (d *TLSData) issued() time.Time {
	if cert := d.leaf(); cert != nil {
		return cert.NotBefore
	}
	return time.Time{}
}

// certName names a certificate in the log: its serial and its dates.
func (d *TLSData) certName() string {
	cert := d.leaf()
	if cert == nil {
		return "no readable certificate"
	}
	return fmt.Sprintf("serial %x, %s to %s", cert.SerialNumber,
		cert.NotBefore.UTC().Format(time.RFC3339), cert.NotAfter.UTC().Format(time.RFC3339))
}

// sameCert compares what the two hold, not where they are in memory.
func sameCert(a, b *TLSData) bool {
	return a == b || a != nil && b != nil && bytes.Equal(a.TLSCert, b.TLSCert)
}

// checkNewer says why found does not follow held, or nil. The CA is the one that
// this pod holds already: a CA beside found is never trusted. The errors are fixed
// texts, so nothing of a foreign certificate gets into the log.
func checkNewer(found, held *TLSData, now time.Time) error {
	cert, present := found.leaf(), held.leaf()
	if cert == nil {
		return errors.New("it can not be read")
	}
	if _, rest := pem.Decode(found.TLSCert); len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("it holds more than one certificate")
	}
	if present == nil {
		return errors.New("the present certificate can not be read")
	}
	if !cert.NotBefore.After(present.NotBefore) {
		return errors.New("it is not newer than the present one")
	}
	if !now.Before(cert.NotAfter) {
		return errors.New("it is expired")
	}
	if !isClusterAgent(cert) {
		return errors.New("it is not for a cluster agent")
	}
	if _, err := tls.X509KeyPair(found.TLSCert, found.TLSKey); err != nil {
		return errors.New("its key does not fit")
	}
	if !bytes.Equal(cert.RawSubject, present.RawSubject) {
		return errors.New("it has another subject")
	}
	if !slices.Equal(slices.Sorted(slices.Values(cert.DNSNames)), slices.Sorted(slices.Values(present.DNSNames))) {
		return errors.New("it has other DNS names")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(held.CACert) {
		return errors.New("this pod holds no CA to check it")
	}
	// As in checkMintedCertificate: a local clock behind the one of Nodeward must
	// not refuse a fresh certificate.
	at := now
	if at.Before(cert.NotBefore) {
		at = cert.NotBefore
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:       roots,
		CurrentTime: at,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return errors.New("the CA of this pod did not sign it for a client")
	}
	return nil
}

// setTLS makes tlsData the certificate of this pod and remembers the one before
// it. The caller holds tlsMu.
func (sm *streamManager) setTLS(tlsData *TLSData) {
	if sm.replacedCerts == nil {
		sm.replacedCerts = map[[sha256.Size]byte]bool{}
	}
	if sm.clusterAgentTLS != nil {
		sm.replacedCerts[sha256.Sum256(sm.clusterAgentTLS.TLSCert)] = true
	}
	sm.clusterAgentTLS = tlsData
}

// moveSoon asks the reconnect goroutine to move the open stream to the present
// certificate.
func (sm *streamManager) moveSoon() {
	select {
	case sm.renewed <- struct{}{}:
	default: // a signal waits already, or a test runs no stream
	}
}

// takeNewer makes found the certificate of this pod when it follows the present
// one. It reports whether the pod uses found now.
func (sm *streamManager) takeNewer(found *TLSData) bool {
	sm.tlsMu.Lock()
	held := sm.clusterAgentTLS
	if sameCert(found, held) {
		sm.tlsMu.Unlock()
		return true
	}
	err := checkNewer(found, held, time.Now())
	if err == nil && sm.replacedCerts[sha256.Sum256(found.TLSCert)] {
		err = errors.New("this pod replaced it before")
	}
	if err != nil {
		note := fmt.Sprintf("Cert monitor: not using the certificate in the Secret (%s): %v", found.certName(), err)
		again := note == sm.lastRefusal
		sm.lastRefusal = note
		sm.tlsMu.Unlock()
		if !again {
			log.Print(note)
		}
		return false
	}
	sm.setTLS(&TLSData{TLSCert: found.TLSCert, TLSKey: found.TLSKey, CACert: held.CACert})
	sm.tlsMu.Unlock()
	log.Printf("Cert monitor: another agent pod renewed the certificate; using the one in the Secret now (%s)", found.certName())
	sm.moveSoon()
	return true
}

// lookForNewer reads the Secret once and takes a newer certificate from it. A
// Secret that can not be read changes nothing. It reports whether the
// certificate of this pod changed.
func (sm *streamManager) lookForNewer() bool {
	if sm.k8s == nil {
		return false // a test without a cluster
	}
	ctx, cancel := context.WithTimeout(context.Background(), certLookTimeout)
	defer cancel()
	found, err := sm.k8s.GetClusterAgentTLS(ctx)
	if err != nil {
		log.Printf("Cert monitor: can not look for a newer certificate, keeping the present one: %v", err)
		return false
	}
	before := sm.currentTLS()
	return sm.takeNewer(found) && !sameCert(before, sm.currentTLS())
}

// lookAfterStart looks at each tick, certLooks times: the pod that this one
// replaces can still renew, or store what it renewed.
func (sm *streamManager) lookAfterStart(ctx context.Context, ticks <-chan time.Time) {
	for range certLooks {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			sm.lookForNewer()
		}
	}
}

// unsaved is a renewed certificate that is not in the Secret yet, or nil.
func (sm *streamManager) unsaved() *TLSData {
	sm.tlsMu.Lock()
	defer sm.tlsMu.Unlock()
	return sm.unsavedTLS
}

func (sm *streamManager) setUnsaved(tlsData *TLSData) {
	sm.tlsMu.Lock()
	defer sm.tlsMu.Unlock()
	sm.unsavedTLS = tlsData
}

// storeRenewed writes the unsaved certificate to the Secret, or takes the newer
// one that is there. The caller holds renewMu.
func (sm *streamManager) storeRenewed(ctx context.Context) error {
	own := sm.unsaved()
	kept, err := sm.k8s.SetClusterAgentTLS(ctx, own)
	if err != nil {
		// %v: a refusal of the API server is not a refusal of Nodeward.
		return fmt.Errorf("failed to update cluster-agent-tls secret: %v", err)
	}
	if kept != nil && kept.issued().After(own.issued()) && !sm.takeNewer(kept) {
		return errors.New("the cluster-agent-tls secret holds a newer certificate that this pod can not use")
	}
	sm.setUnsaved(nil)
	return nil
}

// runningManager is the manager of this process, for FinishRenewal.
var runningManager = make(chan *streamManager, 1)

// FinishRenewal runs at the end of the process. Nobody else has a renewed
// certificate that is not stored yet, and the one before it ends soon. So it waits
// for a renewal that runs and stores its result, for at most timeout.
func FinishRenewal(timeout time.Duration) {
	select {
	case sm := <-runningManager:
		sm.finishRenewal(timeout, time.Second)
	default: // the agent never got as far as a certificate
	}
}

func (sm *streamManager) finishRenewal(timeout, every time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var last error
	for {
		if sm.renewMu.TryLock() {
			var err error
			if sm.unsaved() != nil {
				err = sm.storeRenewed(ctx)
			}
			if err == nil {
				return // still locked: no renewal starts while the process ends
			}
			sm.renewMu.Unlock()
			last = err
		}
		select {
		case <-ctx.Done():
			log.Printf("Cert monitor: this pod ends with a renewal that is not stored (last error: %v)", last)
			return
		case <-time.After(every):
		}
	}
}
