package agentstream

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/runos-official/clusteragent/agentstream/l2sec"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	renewalThresholdDays = 30
	certCheckInterval    = 24 * time.Hour

	// After Nodeward stored a renewal, the old certificate is valid for 5 more
	// minutes. An agent that did not get the answer asks again inside that time:
	// a request takes a minute at most, so the second one starts within 90
	// seconds and the third one within 3.5 minutes.
	renewalRetryStart = 30 * time.Second
	renewalRetryMax   = time.Hour
)

// ParseCertExpiry parses the TLS certificate and returns its expiration time
func ParseCertExpiry(tlsData *TLSData) (time.Time, error) {
	block, _ := pem.Decode(tlsData.TLSCert)
	if block == nil {
		return time.Time{}, fmt.Errorf("failed to decode PEM block from TLS cert")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to parse certificate: %w", err)
	}

	return cert.NotAfter, nil
}

// LogCertStatus logs certificate details at startup
func LogCertStatus(tlsData *TLSData) {
	block, _ := pem.Decode(tlsData.TLSCert)
	if block == nil {
		log.Println("WARNING: Failed to decode certificate PEM block")
		return
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		log.Printf("WARNING: Failed to parse certificate: %v", err)
		return
	}

	now := time.Now()
	daysRemaining := int(cert.NotAfter.Sub(now).Hours() / 24)

	log.Println("=== Cluster Agent Certificate Status ===")
	log.Printf("  Subject:    %s", cert.Subject.CommonName)
	log.Printf("  Issuer:     %s", cert.Issuer.CommonName)
	log.Printf("  Not Before: %s", cert.NotBefore.Format(time.RFC3339))
	log.Printf("  Not After:  %s", cert.NotAfter.Format(time.RFC3339))

	if daysRemaining < 0 {
		log.Printf("  Status:     EXPIRED (%d days ago)", -daysRemaining)
	} else if daysRemaining <= renewalThresholdDays {
		log.Printf("  Status:     EXPIRING SOON (%d days remaining)", daysRemaining)
	} else {
		log.Printf("  Status:     Valid (%d days remaining)", daysRemaining)
	}

	log.Println("=========================================")
}

// startCertMonitor runs a daily check on the certificate and renews if expiring within threshold.
// Also listens for SIGUSR1 to trigger a manual renewal (e.g. kubectl exec -n runos <pod> -- kill -SIGUSR1 1).
func (sm *streamManager) startCertMonitor() {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGUSR1)

	ticker := time.NewTicker(certCheckInterval)
	defer ticker.Stop()
	sm.monitorCert(context.Background(), ticker.C, sigChan, time.After)
}

// monitorCert checks the certificate now and at each tick of daily, and renews
// it at each signal. A renewal that ended without a clear answer runs again
// soon. after is time.After; tests set it.
func (sm *streamManager) monitorCert(ctx context.Context, daily <-chan time.Time, signals <-chan os.Signal, after func(time.Duration) <-chan time.Time) {
	var again <-chan time.Time // nil: no renewal is open
	tries := 0
	plan := func(err error) {
		if err == nil || clearRefusal(err) {
			again, tries = nil, 0
			return
		}
		wait := renewalRetryWait(tries)
		if sm.unsaved() != nil {
			// Only this pod has the new certificate, and a restart would lose it.
			// The write asks nobody but the API server of the cluster.
			wait = time.Minute - fullJitter(30*time.Second, nil)
		} else {
			tries++
		}
		log.Printf("Cert monitor: the renewal ended without a clear answer; trying again in %s", wait.Round(time.Second))
		again = after(wait)
	}

	// Check immediately on start
	plan(sm.checkAndRenew())

	for {
		select {
		case <-ctx.Done():
			return
		case <-daily:
			if again == nil {
				plan(sm.checkAndRenew())
			}
		case <-again:
			// Only this pod has a renewed certificate that is not stored yet, so
			// it stores that one also after it stepped aside.
			if Displaced() && sm.unsaved() == nil {
				log.Println("Cert monitor: this pod stepped aside for a newer agent pod; not trying the renewal again")
				again, tries = nil, 0
				continue
			}
			err := sm.renewNow()
			if err != nil {
				log.Printf("Cert monitor: renewal failed: %v", err)
			}
			plan(err)
		case <-signals:
			if Displaced() {
				log.Println("Cert monitor: received SIGUSR1, but this pod stepped aside for a newer agent pod; not renewing")
				continue
			}
			log.Println("Cert monitor: received SIGUSR1, forcing certificate renewal...")
			err := sm.renewNow()
			if err != nil {
				log.Printf("Cert monitor: manual renewal failed: %v", err)
			}
			plan(err)
		}
	}
}

// renewalRetryWait is the wait before try n+1, counted from 0: 30 seconds,
// doubled up to an hour, less up to a quarter, so that the agents do not all ask
// at the same moment after an outage.
func renewalRetryWait(n int) time.Duration {
	wait := renewalRetryMax
	if n < 7 {
		wait = renewalRetryStart << n
	}
	return wait - fullJitter(wait/4, nil)
}

// clearRefusal reports whether Nodeward answered that it does not renew this
// certificate. The same request again gets the same answer, so the next try is
// the daily check. Every other failure can hide a renewal that Nodeward stored.
func clearRefusal(err error) bool {
	st, ok := status.FromError(err)
	if !ok {
		return false
	}
	switch st.Code() {
	case codes.FailedPrecondition, codes.Unauthenticated, codes.InvalidArgument, codes.NotFound, codes.Unimplemented:
		return true
	case codes.PermissionDenied:
		// A used nonce means that Nodeward already had this request.
		return !strings.Contains(st.Message(), "nonce was already used")
	}
	return false
}

func (sm *streamManager) renewNow() error {
	if sm.renew != nil {
		return sm.renew()
	}
	return sm.renewCert()
}

// checkAndRenew renews the certificate when it is close to its end. It returns
// the error of the renewal.
func (sm *streamManager) checkAndRenew() error {
	// A pod that stepped aside for a newer agent pod leaves the shared
	// certificate Secret to the pod that holds the connection.
	if Displaced() {
		log.Println("Cert monitor: this pod stepped aside for a newer agent pod; skipping the check")
		return nil
	}

	// Always log cert status on each daily check
	LogCertStatus(sm.currentTLS())

	expiry, err := ParseCertExpiry(sm.currentTLS())
	if err != nil {
		log.Printf("Cert monitor: failed to parse certificate: %v", err)
		return nil
	}

	daysRemaining := int(time.Until(expiry).Hours() / 24)

	if daysRemaining > renewalThresholdDays {
		return nil
	}

	if daysRemaining < 0 {
		log.Printf("Cert monitor: certificate has EXPIRED, attempting renewal...")
	} else {
		log.Printf("Cert monitor: certificate expiring within %d days, initiating renewal...", renewalThresholdDays)
	}

	err = sm.renewNow()
	if err != nil {
		log.Printf("Cert monitor: renewal failed: %v", err)
	}
	return err
}

func (sm *streamManager) renewCert() error {
	sm.renewMu.Lock()
	defer sm.renewMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	defer cancel()

	if sm.unsaved() == nil {
		if sm.lookForNewer() {
			log.Println("Cert monitor: no renewal, because the Secret had a newer certificate")
			return nil
		}

		// Connect using current credentials to request renewal
		presented := sm.currentTLS()
		dial := sm.dialRenewal
		if dial == nil {
			dial = func(ctx context.Context) (l2sec.NodewardClient, func(), error) {
				return sm.dialForRenewal(ctx, presented)
			}
		}
		client, closeConn, err := dial(ctx)
		if err != nil {
			return fmt.Errorf("failed to connect for renewal: %w", err)
		}
		defer closeConn()

		log.Println("Cert monitor: requesting new certificate from Nodeward...")
		// A fresh key stays in this pod; only its CSR goes to nodeward. The
		// current key signs the proof. Old credentials stay until this succeeds.
		newTLS, err := requestRenewedCertificate(ctx, client, presented)
		if err != nil {
			return fmt.Errorf("RegenerateCertificate RPC failed: %w", err)
		}
		sm.setUnsaved(newTLS)

		// The old certificate ends soon, so the open stream and the next
		// connection use the new one, also when the Secret can not be written
		// now.
		sm.useRenewedTLS(newTLS)
	}

	if err := sm.storeRenewed(ctx); err != nil {
		return err
	}

	log.Println("Cert monitor: certificate renewed successfully")
	LogCertStatus(sm.currentTLS())

	return nil
}

func (sm *streamManager) dialForRenewal(ctx context.Context, presented *TLSData) (l2sec.NodewardClient, func(), error) {
	client, conn, err := ConnectToServer(presented, sm.serverHost, ctx)
	if err != nil {
		return nil, nil, err
	}
	return client, func() { conn.Close() }, nil
}
