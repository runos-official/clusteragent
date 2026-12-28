package webhook

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/clusteragent/agentstream"
	"github.com/runos-official/clusteragent/datastore"
	"github.com/runos-official/clusteragent/harborclient"
)

// installPull lets send stand for the registry.
func installPull(t *testing.T, send func(io.Writer) error) {
	t.Helper()
	prevLoad, prevClaim, prevConfig, prevPull := loadPullToken, claimUploadToken, readBuildKitConfig, pullArchive
	t.Cleanup(func() {
		loadPullToken, claimUploadToken, readBuildKitConfig, pullArchive = prevLoad, prevClaim, prevConfig, prevPull
	})
	loadPullToken = func(string) (*datastore.UploadToken, error) {
		return &datastore.UploadToken{DeployConfig: "app-aaaaa:upload-1", ExpiresAt: time.Now().Add(time.Minute)}, nil
	}
	claimUploadToken = func(string, *time.Time) error { return nil }
	readBuildKitConfig = func(context.Context) (*agentstream.BuildKitConfig, error) { return &agentstream.BuildKitConfig{}, nil }
	pullArchive = func(_ context.Context, _ harborclient.Config, _, _ string, w io.Writer) error { return send(w) }
}

// pullStored serves one stored archive through the download handler.
func pullStored(t *testing.T, send func(io.Writer) error) *httptest.ResponseRecorder {
	t.Helper()
	installPull(t, send)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	w := httptest.NewRecorder()
	HandleCLIPullDownload(w, httptest.NewRequest(http.MethodGet, "/cli-pull/0123456789abcdef", nil))
	if left, err := filepath.Glob(filepath.Join(tmp, "*")); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
	return w
}

func storedBytes(data []byte) func(io.Writer) error {
	return func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}
}

func TestPullSendsTheStoredArchiveOfTheCLIAsItIs(t *testing.T) {
	data := sourceArchive(t, oddFolders(), append(oddNames(), "runos.yaml", "runos.ab1.aaaaa.yaml", "runos.service.myDB.yaml", "overrides/x.yaml", "src/overrides/x.css", "src/Overrides/y.css", "docs/runos.md", "runos.go", "runos.yml", "app.config.env", ".dockerignore"))
	w := pullStored(t, storedBytes(data))
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), data) {
		t.Fatalf("status %d, %d bytes, want 200 and the %d stored bytes", w.Code, w.Body.Len(), len(data))
	}
	if w.Header().Get("Content-Type") != "application/gzip" || w.Header().Get("Content-Length") != strconv.Itoa(len(data)) {
		t.Errorf("headers: %v", w.Header())
	}
}

func TestPullSendsRegularFilesAndFoldersOnly(t *testing.T) {
	cases := otherKinds(t)
	for _, name := range []string{
		".git/config", "sub/.Git/hooks/x", ".git./config", `a\.env`, "sub/git~1/x", "x/../Runos.yaml", "runos.yaml:x", "runo\u017f.yaml",
		"runos.ab1.bbbbb.yaml", "runos.ab1.bbbbb.yml", "runos.ab1.aaaaa.x.yaml", "runos.ab1.bbbbb.aaaaa.yaml", "runos.aaaaa.yaml", "runos.ab1.bbbbb/runos.yaml", "runos.ab1.bbbbb/x", "sub/Runos.x/y",
		"services/x/runos.yaml", "sub/RUNOS.yaml", "sub/runos.ab1.aaaaa.yaml", "sub/runos.service.x.yaml", "runos.ab1.bbbbb.config.env", "sub\\runos.yaml",
		".env", "sub/.ssh/x", ".runos.ab1.aaaaa.env", "RUNOS.YAML", "Runos.ab1.aaaaa.yaml", ".Secret-Files/x", "Overrides/x.yaml",
		".RUNOS.ab1.aaaaa.env", "runos.yaml.", `\folder\x`, `C:\x`, `a\..\..\x`, "../x",
	} {
		cases["name "+name] = buildTarGz(t, []tarEntry{{name: "Dockerfile", typeflag: tar.TypeReg}, {name: name, typeflag: tar.TypeReg, body: "x"}})
	}
	whole := sourceArchive(t, nil, []string{"Dockerfile", "a", "b"})
	cases["cut off"] = whole[:len(whole)/2]
	cases["no archive"] = []byte("not a gzip stream")
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			w := pullStored(t, storedBytes(data))
			if w.Code != http.StatusUnprocessableEntity || bytes.Contains(w.Body.Bytes(), data) {
				t.Errorf("status %d, want 422 and none of the archive", w.Code)
			}
			if strings.HasPrefix(w.Header().Get("Content-Type"), "application/gzip") {
				t.Error("the refusal says it is an archive")
			}
		})
	}
}

func TestPullHoldsTheLimitsOfAnUpload(t *testing.T) {
	prevFile, prevTotal := MaxFileSize, MaxTotalExtractedBytes
	t.Cleanup(func() { MaxFileSize, MaxTotalExtractedBytes = prevFile, prevTotal })
	MaxFileSize = 4
	if w := pullStored(t, storedBytes(sourceArchive(t, nil, []string{"12345"}))); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("a file over the limit: status %d, want 422", w.Code)
	}
	MaxFileSize, MaxTotalExtractedBytes = 5, 9
	if w := pullStored(t, storedBytes(sourceArchive(t, nil, []string{"12345", "54321"}))); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("a total over the limit: status %d, want 422", w.Code)
	}
	var sent int64
	w := pullStored(t, func(w io.Writer) error {
		block := make([]byte, 1<<20)
		for sent = 0; sent < 2*MaxUploadSize; {
			n, err := w.Write(block)
			sent += int64(n)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if w.Code != http.StatusUnprocessableEntity || sent > MaxUploadSize+1<<20 {
		t.Errorf("an archive over the upload size: status %d after %d bytes, want 422 at the limit", w.Code, sent)
	}
}

func TestPullSaysWhenTheRegistryFails(t *testing.T) {
	w := pullStored(t, func(w io.Writer) error {
		_, _ = w.Write([]byte("half"))
		return errors.New("get https://registry.example/v2: private answer")
	})
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "registry.example") || strings.Contains(w.Body.String(), "half") {
		t.Errorf("status %d %q, want 502 with no address and no part of the archive", w.Code, w.Body.String())
	}
}

func TestPullsWaitForEachOther(t *testing.T) {
	prevSlots, prevWait := pullSlots, pullSlotWait
	t.Cleanup(func() { pullSlots, pullSlotWait = prevSlots, prevWait })
	pullSlots, pullSlotWait = make(chan struct{}, 1), 10*time.Millisecond
	data := sourceArchive(t, nil, []string{"Dockerfile"})

	pullSlots <- struct{}{}
	w := pullStored(t, storedBytes(data))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" || bytes.Contains(w.Body.Bytes(), data) {
		t.Errorf("no slot left: status %d, want 503 with Retry-After and no archive", w.Code)
	}
	<-pullSlots
	for range 2 {
		if w := pullStored(t, storedBytes(data)); w.Code != http.StatusOK {
			t.Errorf("a free slot: status %d, want 200", w.Code)
		}
	}
}

// The limits of the server count from the request on. A registry that takes longer than
// they do still gets the client a whole archive, or a status with a reason.
func TestPullAnswersAfterTheTimeOfTheServer(t *testing.T) {
	data := sourceArchive(t, nil, []string{"Dockerfile"})
	refused := buildTarGz(t, []tarEntry{{name: "runos.x/y", typeflag: tar.TypeReg}})
	prev, prevCheck := downloadTime, checkTime
	t.Cleanup(func() { downloadTime, checkTime = prev, prevCheck })
	for _, tc := range []struct {
		name        string
		time, check time.Duration
		send        func(context.Context, io.Writer) error
		want        int
	}{
		{"slow", time.Minute, prevCheck, func(_ context.Context, w io.Writer) error {
			time.Sleep(400 * time.Millisecond)
			return storedBytes(data)(w)
		}, http.StatusOK},
		{"no answer", 400 * time.Millisecond, prevCheck, func(ctx context.Context, _ io.Writer) error {
			<-ctx.Done()
			return ctx.Err()
		}, http.StatusBadGateway},
		{"refusal after a long check", time.Minute, 100*time.Millisecond - time.Minute, func(_ context.Context, w io.Writer) error {
			time.Sleep(400 * time.Millisecond)
			return storedBytes(refused)(w)
		}, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installPull(t, nil)
			downloadTime, checkTime = tc.time, tc.check
			pullArchive = func(ctx context.Context, _ harborclient.Config, _, _ string, w io.Writer) error {
				err := tc.send(ctx, w)
				if ctx.Err() == context.Canceled {
					t.Error("the time of the server ended the request")
				}
				return err
			}
			srv := httptest.NewUnstartedServer(uploadMux())
			srv.Config.ReadTimeout, srv.Config.WriteTimeout = 100*time.Millisecond, 100*time.Millisecond
			srv.Start()
			defer srv.Close()
			resp, err := http.Get(srv.URL + "/cli-pull/0123456789abcdef")
			if err != nil {
				t.Fatalf("no answer: %v", err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != tc.want || (tc.want == http.StatusOK && !bytes.Equal(body, data)) {
				t.Errorf("status %d, %d bytes, err %v, want %d", resp.StatusCode, len(body), err, tc.want)
			}
		})
	}
}

// The reason says what to do, when a new deploy of the same source would not help.
func TestPullSaysHowToGetRidOfAName(t *testing.T) {
	w := pullStored(t, storedBytes(buildTarGz(t, []tarEntry{{name: "Overrides/x.css", typeflag: tar.TypeReg}})))
	if got := w.Body.String(); !strings.Contains(got, `"Overrides/x.css"`) || !strings.Contains(got, "rename it") {
		t.Errorf("answer %q, want the entry and what to do with it", got)
	}
}
