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
// directory, a git template whose hook refuses every commit, and git config from
// each source (a file, GIT_CONFIG_COUNT and git -c, which arrives as
// GIT_CONFIG_PARAMETERS) that signs every commit with a signer that fails. A
// fixture that inherits any of them fails.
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
	template := filepath.Join(tmp, "template")
	if err := os.MkdirAll(filepath.Join(template, "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(template, "hooks", "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(),
		"GIT_TEMPLATE_DIR="+template,
		"GIT_CONFIG_PARAMETERS='commit.gpgsign=true' 'gpg.program=false'",
		"GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=commit.gpgsign", "GIT_CONFIG_VALUE_0=true",
		"GIT_CONFIG_KEY_1=gpg.program", "GIT_CONFIG_VALUE_1=false",
		"GOWORK="+work,
		"GIT_DIR="+filepath.Join(tmp, "foreign.git"),
		"GIT_WORK_TREE="+tmp,
		"GIT_CONFIG_GLOBAL="+gitconfig,
		// The gate chain of a final runs this test with its own two branches.
		"RUNOS_RELEASE_INTEGRATION_BRANCH=dev", "RUNOS_RELEASE_RECORD_BRANCH=main",
	)
}

// gateChainRun is the one command both release pipelines run for the gate chain.
// release.sh treats --check with an empty version as the code-gates-only mode,
// so a real release must never reach this step with an empty version. The two
// branches are those of the target: without them the gate checks dev, and the
// next step tags the branch of the target.
const gateChainRun = `RUNOS_RELEASE_INTEGRATION_BRANCH="${{ target.branch }}" ` +
	`RUNOS_RELEASE_RECORD_BRANCH="${{ target.deployed_branch }}" ` +
	`scripts/release.sh "${{ version }}" --check`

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

// A fixture that git could not make ends the script with an error. A case in a
// half-made fixture can pass for the wrong reason (FCR 2977).
func TestReleaseScriptTestStopsWhenAFixtureCannotBeMade(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	recordScriptInputs(t)
	bin := t.TempDir()
	stub := "#!/bin/sh\n[ \"$1\" != commit ] || exit 1\nexec '" + git + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join("..", "scripts", "release-check-test.sh"))
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "cannot make fixture a") || strings.Contains(string(out), " passed, ") {
		t.Errorf("err = %v, want a stop at the first fixture:\n%s", err, out)
	}
}
