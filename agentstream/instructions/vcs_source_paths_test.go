package instructions

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runos-official/clusteragent/commons"
)

// sourceRepo is a real repository with one commit. A value that starts with "-> " is a link.
func sourceRepo(t *testing.T, files map[string]string) (url, sha string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if target, isLink := strings.CutPrefix(body, "-> "); isLink {
			err = os.Symlink(target, p)
		} else {
			err = os.WriteFile(p, []byte(body), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "one")
	return "file://" + dir, git("rev-parse", "HEAD")
}

// fetchSource runs VCS_FETCH_SOURCE and returns the answer with the paths that a build would use.
func fetchSource(t *testing.T, files map[string]string, configPath string) (VcsFetchSourceResponse, VcsWorkdirBuildPaths) {
	t.Helper()
	url, sha := sourceRepo(t, files)
	return fetchSourceFrom(t, url, sha, configPath)
}

func fetchSourceFrom(t *testing.T, url, sha, configPath string) (VcsFetchSourceResponse, VcsWorkdirBuildPaths) {
	t.Helper()
	payload, err := commons.JsonB64Encode(VcsFetchSourceRequest{OSID: "app-paths", SHA: sha, RepoCloneURL: url, ConfigPath: configPath})
	if err != nil {
		t.Fatal(err)
	}
	_, answer, err := VcsFetchSource(payload)
	if err != nil {
		t.Fatal(err)
	}
	var resp VcsFetchSourceResponse
	if err := commons.JsonB64Decode(answer, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success {
		return resp, VcsWorkdirBuildPaths{}
	}
	paths, ok := vcsWorkdirCacheGet("app-paths", sha, "")
	if !ok {
		t.Fatal("a fetch that worked left no workdir")
	}
	t.Cleanup(func() { _ = os.RemoveAll(paths.Workdir) })
	return resp, paths
}

// Every path that comes from a repository names something in that repository.
func TestVcsFetchSource_ManifestPaths(t *testing.T) {
	outside := t.TempDir()
	for name, body := range map[string]string{
		"values.env": "KEY=other", "runos.yaml": "name: other\n", "runos.service.x.yaml": "name: other\n", "Dockerfile": "FROM other",
	} {
		if err := os.WriteFile(filepath.Join(outside, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	to := func(name string) string { return "-> " + filepath.Join(outside, name) }
	cases := []struct {
		name, configPath string
		files            map[string]string
	}{
		{"runos.yaml", "", map[string]string{"runos.yaml": to("runos.yaml"), "Dockerfile": "FROM a"}},
		{"folder of runos.yaml", "app/runos.yaml", map[string]string{"app": to(""), "Dockerfile": "FROM a"}},
		{"env", "", map[string]string{"runos.yaml": "env: a.env\n", "a.env": to("values.env")}},
		{"folder of env", "", map[string]string{"runos.yaml": "env: conf/values.env\n", "conf": to("")}},
		{"secretEnv", "", map[string]string{"runos.yaml": "secretEnv: s.env\n", "s.env": to("values.env")}},
		{"service file", "", map[string]string{"runos.yaml": "name: a\n", "runos.service.x.yaml": to("runos.service.x.yaml")}},
		{"sourceDir", "", map[string]string{"runos.yaml": "sourceDir: src\n", "src": to("")}},
		{"folder below sourceDir", "", map[string]string{"runos.yaml": "sourceDir: a/b\n", "a": "-> " + filepath.Dir(outside), "x": "x"}},
		{"folder of the Dockerfile", "", map[string]string{"runos.yaml": "dockerfile: docker/Dockerfile\n", "docker": to("")}},
		{"folder of a missing Dockerfile", "", map[string]string{"runos.yaml": "dockerfile: docker/none\n", "docker": to("")}},
		{"Dockerfile", "", map[string]string{"runos.yaml": "name: a\n", "Dockerfile": to("Dockerfile")}},
		{"two links", "", map[string]string{"runos.yaml": "sourceDir: out\n", "x/y/up": "-> ../..", "out": "-> x/y/up/.."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, paths := fetchSource(t, tc.files, tc.configPath)
			if resp.Success {
				t.Errorf("the fetch takes it: %+v, paths %+v", resp, paths)
			}
			if strings.Contains(resp.Message, "KEY=") {
				t.Errorf("message %q", resp.Message)
			}
		})
	}
}

// Links inside a repository are normal, and each path keeps its meaning.
func TestVcsFetchSource_LinksInsideTheRepositoryWork(t *testing.T) {
	resp, paths := fetchSource(t, map[string]string{
		"shared/values.env":           "KEY=shared",
		"shared/service.yaml":         "name: svc\n",
		"shared/app.yaml":             "sourceDir: src\ndockerfile: ../docker/Dockerfile\nenv: ./a.env\nsecretEnv: gone.env\n",
		"apps/a/runos.yaml":           "-> ../../shared/app.yaml",
		"apps/a/a.env":                "-> ../../shared/values.env",
		"apps/a/gone.env":             "-> ../../not/there.env",
		"apps/a/runos.service.x.yaml": "-> ../../shared/service.yaml",
		"apps/a/src":                  "-> ../../code/a",
		"apps/a/docker":               "-> ../../build",
		"code/a/main.txt":             "x",
		"build/Dockerfile":            "-> Dockerfile.prod",
		"build/Dockerfile.prod":       "FROM a",
	}, "apps/a/runos.yaml")
	if !resp.Success {
		t.Fatalf("refused: %s", resp.Message)
	}
	if resp.ResolvedEnvVars == nil || (*resp.ResolvedEnvVars)["KEY"] != "shared" {
		t.Errorf("env: %v", resp.ResolvedEnvVars)
	}
	if resp.ResolvedSecretEnvVars != nil {
		t.Errorf("a secret file that is not there must leave the secrets as they are: %v", resp.ResolvedSecretEnvVars)
	}
	if len(resp.ServiceYamls) != 1 || resp.ServiceYamls[0].Filename != "runos.service.x.yaml" ||
		resp.ServiceYamls[0].ContentsBase64 != base64.StdEncoding.EncodeToString([]byte("name: svc\n")) {
		t.Errorf("service files: %+v", resp.ServiceYamls)
	}
	want := VcsWorkdirBuildPaths{
		Workdir:            paths.Workdir,
		ContextPath:        filepath.Join(paths.Workdir, "code/a"),
		DockerfileDir:      filepath.Join(paths.Workdir, "build"),
		DockerfileFilename: "Dockerfile",
	}
	if paths != want {
		t.Errorf("paths %+v, want %+v", paths, want)
	}
}

// readRunosYaml resolves the path of a manifest by itself, before it reads the file.
func TestReadRunosYaml_ResolvesThePathFirst(t *testing.T) {
	const marker = "made-up-marker"
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	if err := os.WriteFile(outside, []byte("name: ["+marker+"\n"+marker+": {\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workdir := t.TempDir()
	link := filepath.Join(workdir, "runos.yaml")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	encoded, paths, err := readRunosYaml(link, workdir, workdir)
	if err == nil {
		t.Fatalf("read %d bytes, paths %+v, want a refusal", len(encoded), paths)
	}
	if encoded != "" || strings.Contains(err.Error(), marker) {
		t.Errorf("contents %q, error %v, want only the path in it", encoded, err)
	}
}
