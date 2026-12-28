package webhook

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/runos-official/clusteragent/datastore"
	"github.com/runos-official/clusteragent/harborclient"
)

// Variables so tests can replace the datastore and Harbor.
var (
	loadPullToken = datastore.GetPullToken
	pullArchive   = harborclient.PullArchive
)

// pullSlots is how many downloads run at the same time. Each one keeps its archive
// in a temporary file of up to MaxUploadSize, so this bounds the disk and the CPU time they use.
var pullSlots = make(chan struct{}, 2)

// pullSlotWait is how long a download waits for a slot before it asks to retry.
var pullSlotWait = 30 * time.Second

// downloadTime bounds reading an archive from the registry, and sending it. A test
// makes it shorter.
var downloadTime = 5 * time.Minute

// checkTime is more than the check of the largest archive takes on the CPU share of
// this pod. A test changes it.
var checkTime = 2 * time.Minute

// allowTime gives the answer of a download d from now. The server counts its own
// limit from the request on, and that would cut off a refusal that comes late.
func allowTime(w http.ResponseWriter, d time.Duration) {
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d)); err != nil {
		log.Printf("Pull: failed to set the time for the download: %v", err)
	}
}

// errArchiveTooLarge says that a stored archive is over MaxUploadSize. Every
// archive came in through an upload of at most that size.
var errArchiveTooLarge = errors.New("the stored archive is over the upload limit")

// cappedWriter refuses to write more than left bytes.
type cappedWriter struct {
	w    io.Writer
	left int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.left {
		return 0, errArchiveTooLarge
	}
	n, err := c.w.Write(p)
	c.left -= int64(n)
	return n, err
}

// HandleCLIPullDownload sends a previously archived CLI tarball back to the
// caller. Mirrors HandleCLIDeployUpload's single-use token validation. It reads the
// whole archive first (checkPullArchive) and then sends exactly the bytes it read,
// so a refusal and a failure of the registry both have a status of their own.
func HandleCLIPullDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	pathParts := strings.Split(strings.TrimPrefix(r.URL.Path, "/cli-pull/"), "/")
	if len(pathParts) == 0 || pathParts[0] == "" {
		http.Error(w, "Token required", http.StatusBadRequest)
		return
	}
	token := pathParts[0]

	pullToken, err := loadPullToken(token)
	if err != nil {
		log.Printf("Pull token lookup failed: %v", err)
		http.Error(w, "Invalid token", http.StatusUnauthorized)
		return
	}

	if time.Now().After(pullToken.ExpiresAt) {
		log.Printf("Pull token expired: %s", token[:8])
		http.Error(w, "Token expired", http.StatusUnauthorized)
		return
	}

	if pullToken.Used {
		log.Printf("Pull token already used: %s", token[:8])
		http.Error(w, "Token already used", http.StatusUnauthorized)
		return
	}

	osid, cliUploadID, ok := strings.Cut(pullToken.DeployConfig, ":")
	if !ok || osid == "" || cliUploadID == "" {
		log.Printf("Pull token has malformed deploy_config: %q", pullToken.DeployConfig)
		http.Error(w, "Token payload invalid", http.StatusInternalServerError)
		return
	}

	ctx := r.Context()

	buildkitConfig, err := readBuildKitConfig(ctx)
	if err != nil {
		log.Printf("Pull: failed to get BuildKit config: %v", err)
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}

	select {
	case pullSlots <- struct{}{}:
		defer func() { <-pullSlots }()
	case <-time.After(pullSlotWait):
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Too many downloads at the same time, retry shortly", http.StatusServiceUnavailable)
		return
	case <-ctx.Done():
		return
	}

	allowTime(w, downloadTime+checkTime)

	// The file is there before the claim, so a full disk leaves the token usable.
	// os.CreateTemp makes it readable for this user only.
	spool, err := os.CreateTemp("", "cli-pull-*")
	if err != nil {
		log.Printf("Pull: failed to create a temporary file: %v", err)
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	defer os.Remove(spool.Name())
	defer spool.Close()

	// The atomic claim comes last before the download, so a configuration read
	// that failed leaves the token usable for a retry.
	if err := claimUploadToken(token, nil); err != nil {
		log.Printf("Failed to mark pull token as used: %v", err)
		http.Error(w, "Token validation failed", http.StatusInternalServerError)
		return
	}

	cfg := harborclient.Config{
		URL:      buildkitConfig.HarborURL,
		Username: buildkitConfig.HarborUsername,
		Password: buildkitConfig.HarborPassword,
	}

	pullCtx, cancel := context.WithTimeout(ctx, downloadTime)
	defer cancel()

	err = pullArchive(pullCtx, cfg, osid, cliUploadID, &cappedWriter{w: spool, left: MaxUploadSize})
	if err != nil && !errors.Is(err, errArchiveTooLarge) {
		log.Printf("Pull: failed to read archive osid=%s cliUploadID=%s: %v", osid, cliUploadID, err)
		http.Error(w, "The cluster could not read the stored archive, retry shortly", http.StatusBadGateway)
		return
	}
	if err == nil {
		err = rewindAnd(spool, func(r io.Reader) error {
			return checkPullArchive(r, strings.TrimPrefix(osid, "app-"))
		})
	}
	allowTime(w, downloadTime)
	if err != nil {
		log.Printf("Pull: refused archive osid=%s cliUploadID=%s: %v", osid, cliUploadID, err)
		http.Error(w, fmt.Sprintf("The stored archive cannot be pulled: %v. Deploy the app again to store a new archive.", err), http.StatusUnprocessableEntity)
		return
	}

	err = rewindAnd(spool, func(r io.Reader) error {
		info, err := spool.Stat()
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.tar.gz"`, osid, cliUploadID))
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		_, err = io.Copy(w, r)
		return err
	})
	if err != nil {
		// Headers already sent, can't change status; the client sees a body
		// shorter than its Content-Length.
		log.Printf("Pull: failed to send archive osid=%s cliUploadID=%s: %v", osid, cliUploadID, err)
		return
	}

	log.Printf("Pull: sent archive osid=%s cliUploadID=%s, token=%s...", osid, cliUploadID, token[:8])
}

// rewindAnd calls read with the file from its start.
func rewindAnd(f *os.File, read func(io.Reader) error) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return read(f)
}
