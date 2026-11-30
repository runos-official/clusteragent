package releasecheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// recordScriptInputs reads every file in scripts/. The release tests run those
// files in subprocesses, and Go's test cache only records files that the test
// binary itself opens. Without this read, a changed script can return a stale
// cached pass.
func recordScriptInputs(t *testing.T) {
	t.Helper()
	dir := filepath.Join("..", "scripts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if _, err := os.ReadFile(filepath.Join(dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

// hostileCallerEnv returns the caller's environment plus Go and git settings
// that a developer machine or a hook can carry: a Go workspace, a foreign git
// directory and a global git config that signs every commit with a signer that
// fails. A fixture that inherits any of them fails.
func hostileCallerEnv(t *testing.T) []string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	work := filepath.Join(tmp, "go.work")
	if err := os.WriteFile(work, []byte("go 1.26.0\n\nuse "+root+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitconfig := filepath.Join(tmp, "gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(),
		"GOWORK="+work,
		"GIT_DIR="+filepath.Join(tmp, "foreign.git"),
		"GIT_WORK_TREE="+tmp,
		"GIT_CONFIG_GLOBAL="+gitconfig,
	)
}

// gateChainRun is the one command both release pipelines run for the gate chain.
// release.sh treats --check with an empty version as the code-gates-only mode,
// so a real release must never reach this step with an empty version.
const gateChainRun = `scripts/release.sh "${{ version }}" --check`

// In each pipeline, the gate chain command is unchanged, and the step before it
// refuses an empty version. That order keeps a release run out of the
// code-gates-only mode, which checks no release.
func TestGateChainFollowsAnEmptyVersionRefusal(t *testing.T) {
	placeholders := strings.NewReplacer(
		"${{ version }}", "",
		"${{ target.env }}", "prod",
		"${{ target.branch }}", "dev",
		"${{ target.deployed_branch }}", "main",
	)
	recordScriptInputs(t)
	for _, file := range []string{"release.yml", "release-rc.yml"} {
		t.Run(file, func(t *testing.T) {
			p, _ := readPipeline(t, file)
			gate := -1
			for i, s := range p.Steps {
				if s.Name == "Gate chain" {
					gate = i
				}
			}
			if gate < 1 {
				t.Fatalf("%s has no Gate chain step after a guard step", file)
			}
			if got := strings.TrimSpace(p.Steps[gate].Run); got != gateChainRun {
				t.Fatalf("%s Gate chain runs %q, want %q", file, got, gateChainRun)
			}
			guard := placeholders.Replace(p.Steps[gate-1].Run)
			cmd := exec.Command("bash", "-c", guard)
			cmd.Dir = ".."
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("%s step %q accepts an empty version, so the Gate chain would run in code-gates-only mode:\n%s",
					file, p.Steps[gate-1].Name, out)
			}
		})
	}
}

// The code-gates-only mode of release.sh is tested in a throwaway fixture
// repository. The script runs under hostileCallerEnv, so the test also proves
// that the fixture does not inherit the caller's Go or git settings.
func TestReleaseScriptCodeGatesOnlyMode(t *testing.T) {
	for _, tool := range []string{"git", "go", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	recordScriptInputs(t)
	cmd := exec.Command("bash", filepath.Join("..", "scripts", "release-check-test.sh"))
	cmd.Env = hostileCallerEnv(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("release-check-test.sh failed: %v\n%s", err, out)
	}
}
