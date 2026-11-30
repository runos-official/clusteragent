package releasecheck

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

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

// The code-gates-only mode of release.sh is tested in a throwaway fixture repository.
func TestReleaseScriptCodeGatesOnlyMode(t *testing.T) {
	for _, tool := range []string{"git", "go", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	out, err := exec.Command("bash", filepath.Join("..", "scripts", "release-check-test.sh")).CombinedOutput()
	if err != nil {
		t.Fatalf("release-check-test.sh failed: %v\n%s", err, out)
	}
}
