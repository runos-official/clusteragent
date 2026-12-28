package instructions

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitServer serves the parent folder of a repository over HTTP to one user only, and says how
// many requests came with the right login.
func gitServer(t *testing.T, root, user, password string) (*httptest.Server, *int) {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(out)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*"},
	}
	if _, err := os.Stat(backend.Path); err != nil {
		t.Fatalf("this test needs git-http-backend, a part of git: %v", err)
	}
	served := new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != user || p != password {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "login needed", http.StatusUnauthorized)
			return
		}
		*served++
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, served
}

func TestVcsFetchSource_CheckoutOfAPrivateRepository(t *testing.T) {
	origin, sha := sourceRepo(t, map[string]string{
		"runos.yaml":  "name: a\n",
		"Dockerfile":  "FROM a",
		".gitmodules": "[submodule \"m\"]\n\tpath = m\n\turl = ../other.git\n",
		".lfsconfig":  "[lfs]\n\tlocksverify = false\n",
	})
	dir := strings.TrimPrefix(origin, "file://")
	const user, password = "oauth2", "made/up+login"
	srv, served := gitServer(t, filepath.Dir(dir), user, password)
	host := strings.TrimPrefix(srv.URL, "http://")
	address := "http://" + host + "/" + filepath.Base(dir) + "/.git"
	withLogin := "http://" + user + ":made%2Fup+login@" + host + "/" + filepath.Base(dir) + "/.git"

	resp, paths := fetchSourceFrom(t, withLogin, sha, "")
	if !resp.Success || *served == 0 {
		t.Fatalf("fetch: %s, %d requests with the login", resp.Message, *served)
	}
	err := filepath.WalkDir(paths.Workdir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(p)
		for _, secret := range []string{password, "made%2Fup+login", user + ":"} {
			if bytes.Contains(body, []byte(secret)) {
				t.Errorf("%s holds the login", strings.TrimPrefix(p, paths.Workdir))
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// The build has the repository with its own history and address.
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", paths.Workdir}, args...)...).CombinedOutput()
		if err != nil {
			t.Errorf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := git("log", "-1", "--format=%H %s"); got != sha+" one" {
		t.Errorf("log: %q", got)
	}
	if got := git("status", "--porcelain"); got != "" {
		t.Errorf("status: %q", got)
	}
	if got := git("remote", "get-url", "origin"); got != address {
		t.Errorf("origin: %q, want %q", got, address)
	}
}

func TestVcsFetchSource_RefusedLogin(t *testing.T) {
	origin, sha := sourceRepo(t, map[string]string{"runos.yaml": "name: a\n"})
	dir := strings.TrimPrefix(origin, "file://")
	srv, _ := gitServer(t, filepath.Dir(dir), "oauth2", "another")
	withLogin := strings.Replace(srv.URL, "http://", "http://oauth2:made-up@", 1) + "/" + filepath.Base(dir) + "/.git"
	resp, _ := fetchSourceFrom(t, withLogin, sha, "")
	if resp.Success || strings.Contains(resp.Message, "made-up") || !strings.Contains(resp.Message, "git clone failed") {
		t.Errorf("answer: %+v, want the failed clone without the login", resp)
	}
}

// Whatever git says, the message of a failed fetch has no login in it.
func TestGitFetchSHA_MessageWithoutTheLogin(t *testing.T) {
	bin := t.TempDir()
	stub := "#!/bin/sh\necho \"fatal: ${GIT_CONFIG_KEY_0#url.}\" >&2\necho \"fatal: ${GIT_CONFIG_KEY_0#url.https://}\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	err := gitFetchSHA("https://oauth2:made-up@git.example.test/acme/app.git", strings.Repeat("a", 40), t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "git.example.test") {
		t.Fatalf("error %v, want the words of git", err)
	}
	if strings.Contains(err.Error(), "made-up") {
		t.Errorf("error %v holds the login", err)
	}
}
