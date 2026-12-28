package webhook

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/runos-official/clusteragent/agentstream"
	"github.com/runos-official/clusteragent/datastore"
	"github.com/runos-official/clusteragent/harborclient"
)

// A pull token is for one download. A configuration read that fails must leave
// it unused, so the same token works on the next try (FCR 2518).
func TestCLIPullKeepsTheTokenWhenTheConfigurationReadFails(t *testing.T) {
	prevLoad, prevClaim, prevConfig, prevPull := loadPullToken, claimUploadToken, readBuildKitConfig, pullArchive
	t.Cleanup(func() {
		loadPullToken, claimUploadToken, readBuildKitConfig, pullArchive = prevLoad, prevClaim, prevConfig, prevPull
	})

	used := false
	loadPullToken = func(string) (*datastore.UploadToken, error) {
		return &datastore.UploadToken{DeployConfig: "app-aaaaa:upload-1", ExpiresAt: time.Now().Add(time.Minute), Used: used}, nil
	}
	claimUploadToken = func(string, *time.Time) error {
		if used {
			return errors.New("token already used")
		}
		used = true
		return nil
	}
	var configErr error
	readBuildKitConfig = func(context.Context) (*agentstream.BuildKitConfig, error) {
		return &agentstream.BuildKitConfig{}, configErr
	}
	archive := buildTarGz(t, []tarEntry{{name: "Dockerfile", typeflag: tar.TypeReg, body: "FROM alpine"}})
	pullArchive = func(_ context.Context, _ harborclient.Config, _, _ string, w io.Writer) error {
		if !used {
			t.Error("the archive is sent before the token is claimed")
		}
		_, err := w.Write(archive)
		return err
	}
	pull := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		HandleCLIPullDownload(w, httptest.NewRequest(http.MethodGet, "/cli-pull/0123456789abcdef", nil))
		return w
	}

	configErr = errors.New("the API server did not answer")
	if w := pull(); w.Code != http.StatusInternalServerError || used {
		t.Fatalf("failed read: status = %d, token used = %v, want 500 and an unused token", w.Code, used)
	}
	configErr = nil
	if w := pull(); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), archive) {
		t.Fatalf("retry: status = %d, body = %q, want the archive", w.Code, w.Body.String())
	}
	if w := pull(); w.Code != http.StatusUnauthorized {
		t.Fatalf("second download: status = %d, want 401", w.Code)
	}
}
