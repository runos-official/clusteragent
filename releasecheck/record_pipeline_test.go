package releasecheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The record model. `deployed` holds the last commit that was tagged, a candidate or a final. A
// final on a prod target also fast-forwards `main`, the prod record. The prod target holds
// deployed_branch: main, so a pipeline step reaches the record only through the placeholder, and
// the `main` literal lives in scripts/record-release.sh.

type releasePipeline struct {
	Steps []struct {
		Name   string   `yaml:"name"`
		Run    string   `yaml:"run"`
		Expect []string `yaml:"expect"`
	} `yaml:"steps"`
}

func readPipeline(t *testing.T, name string) (releasePipeline, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", ".foreman", "pipelines", name))
	if err != nil {
		t.Fatal(err)
	}
	var p releasePipeline
	if err := yaml.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p, string(raw)
}

func TestFinalPipelineChecksAndRecordsThroughTheScript(t *testing.T) {
	p, _ := readPipeline(t, "release.yml")
	var names []string
	for _, s := range p.Steps {
		names = append(names, s.Name)
	}
	want := []string{
		"Final comes from the validated candidate",
		"Gate chain",
		"Tag and push",
		"Wait for the release workflow",
		"Verify the published image attestation",
		"Record the release",
	}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("final pipeline steps are %q, want %q", names, want)
	}
	args := `"${{ version }}" "${{ target.env }}" "${{ target.branch }}" "${{ target.deployed_branch }}"`
	if got := p.Steps[0].Run; !strings.Contains(got, "scripts/record-release.sh check "+args) {
		t.Fatalf("the first step must run the record script in check mode with the target values, got:\n%s", got)
	}
	last := p.Steps[len(p.Steps)-1]
	if !strings.Contains(last.Run, "scripts/record-release.sh advance "+args) {
		t.Fatalf("the last step must run the record script in advance mode with the target values, got:\n%s", last.Run)
	}
	// The script prints these three for every release. It prints the main facts for a final on a
	// prod target only and fails itself when main is wrong, so a candidate must not be asked for them.
	if want := []string{"record_branch", "record_after", "record_matches_source"}; !slices.Equal(last.Expect, want) {
		t.Fatalf("the record step expects the facts %q, want %q", last.Expect, want)
	}
}

// A literal record branch in a step defeats the objective-scoped rewrite of
// ${{ target.deployed_branch }}. The retired branch may not appear anywhere in a pipeline.
func TestPipelinesNameNoRetiredAndNoLiteralRecordBranch(t *testing.T) {
	retired := "deployed/" + "prod"
	literal := regexp.MustCompile(`(^|[^\w-])(main|deployed/dev)([^\w/-]|$)`)
	for _, file := range []string{"release.yml", "release-rc.yml"} {
		p, raw := readPipeline(t, file)
		if strings.Contains(raw, retired) {
			t.Errorf("%s names the retired record branch %s", file, retired)
		}
		for _, s := range p.Steps {
			for _, line := range strings.Split(s.Run, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "#") {
					continue
				}
				if literal.MatchString(line) {
					t.Errorf("%s step %q names a record branch literally: %s", file, s.Name, line)
				}
			}
		}
	}
}

// A candidate keeps advancing the record the target names, and nothing else.
func TestCandidatePipelineRecordsOnTheTargetBranch(t *testing.T) {
	p, _ := readPipeline(t, "release-rc.yml")
	last := p.Steps[len(p.Steps)-1]
	if last.Name != "Advance the deployed branch" || !strings.Contains(last.Run, `record="${{ target.deployed_branch }}"`) {
		t.Fatalf("the candidate pipeline must end by advancing ${{ target.deployed_branch }}, got step %q:\n%s", last.Name, last.Run)
	}
}

// The chart names no image version of its own. A default that floats would change the agent of a
// cluster at a pod restart.
func TestTheChartHasNoDefaultImageTag(t *testing.T) {
	chart := filepath.Join("..", "dns01", "deploy")
	raw, err := os.ReadFile(filepath.Join(chart, "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Image struct {
			Tag *string `yaml:"tag"`
		} `yaml:"image"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if values.Image.Tag == nil || *values.Image.Tag != "" {
		t.Errorf("values.yaml must hold an empty image.tag, so that an install without a version stops")
	}
	template, err := os.ReadFile(filepath.Join(chart, "templates", "deployment.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`image: "\{\{ \.Values\.image\.repository \}\}:\{\{ required "[^"]+" \.Values\.image\.tag \}\}"`).Match(template) {
		t.Error("the deployment template must require image.tag")
	}
}

// Every section of the changelog needs text, also the one of a candidate: its release prints it.
func TestChangelogSectionsCheck(t *testing.T) {
	script, err := filepath.Abs(filepath.Join("..", "scripts", "changelog-sections.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const final, candidate = "## v1.4.0\n\n- Final note.\n\n", "## v1.4.0-rc.1\n\n- Candidate note.\n\n"
	for _, tc := range []struct {
		name, text, missing string
	}{
		{name: "both have text", text: "# Changelog\n\n" + final + candidate + "## v1.3.0\n\n- Old.\n"},
		{name: "empty candidate", text: "# Changelog\n\n" + final + "## v1.4.0-rc.1\n\n## v1.3.0\n\n- Old.\n", missing: "v1.4.0-rc.1"},
		{name: "empty final", text: "# Changelog\n\n## v1.4.0\n\n" + candidate + "## v1.3.0\n\n- Old.\n", missing: "v1.4.0"},
		{name: "empty last section", text: "# Changelog\n\n" + final + "## v1.3.0\n", missing: "v1.3.0"},
		{name: "no section", text: "# Changelog\n", missing: "no version section"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "CHANGELOG.md")
			if err := os.WriteFile(file, []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("bash", script, file).CombinedOutput()
			if (err != nil) != (tc.missing != "") {
				t.Fatalf("error = %v\n%s", err, out)
			}
			if tc.missing != "" && !regexp.MustCompile(`(?m)^FAIL: .*`+regexp.QuoteMeta(tc.missing)+`$`).Match(out) {
				t.Fatalf("the output does not name %s:\n%s", tc.missing, out)
			}
		})
	}
	if out, err := exec.Command("bash", script, filepath.Join("..", "CHANGELOG.md")).CombinedOutput(); err != nil {
		t.Errorf("the changelog of this repository: %v\n%s", err, out)
	}
	ci, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ci), "run: bash scripts/changelog-sections.sh CHANGELOG.md") {
		t.Error("CI does not run the changelog check")
	}
}

// The release notes are the text of exactly the tagged version. The test runs the step of the
// workflow itself.
func TestReleaseNotesHoldTheTaggedVersionOnly(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				ID  string `yaml:"id"`
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	var step string
	for _, job := range workflow.Jobs {
		for _, s := range job.Steps {
			if s.ID == "notes" {
				step = s.Run
			}
		}
	}
	if step == "" {
		t.Fatal("release.yml has no step with the id notes")
	}
	const final, first, tenth = "## v1.4.0\n\n- Final note.\n\n", "## v1.4.0-rc.1\n\n- First note.\n\n", "## v1.4.0-rc.10\n\n- Tenth note.\n\n"
	for _, tc := range []struct {
		name, text, version, want string
	}{
		{"final above its candidates", final + tenth + first, "v1.4.0", "- Final note."},
		{"final below its candidates", tenth + first + final, "v1.4.0", "- Final note."},
		{"candidate 1 below candidate 10", final + tenth + first, "v1.4.0-rc.1", "- First note."},
		{"candidate 10", final + tenth + first, "v1.4.0-rc.10", "- Tenth note."},
		{"last section", final + "## v1.3.0 (old)\n\n- Old.\n", "v1.3.0", "- Old."},
		{"no section of its own", first, "v1.4.0", ""},
		{"an empty section", "## v1.4.0\n\n" + first, "v1.4.0", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte("# Changelog\n\n"+tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(dir, "output")
			cmd := exec.Command("bash", "-eo", "pipefail", "-c", step)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GITHUB_REF_NAME="+tc.version, "GITHUB_OUTPUT="+output)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("the step failed: %v\n%s", err, out)
			}
			found, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := strings.TrimSpace(string(found)), "found="+strconv.FormatBool(tc.want != ""); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			notes, err := os.ReadFile(filepath.Join(dir, "release_notes.txt"))
			if err != nil && tc.want != "" {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(string(notes)); got != tc.want {
				t.Errorf("notes = %q, want %q", got, tc.want)
			}
		})
	}
}

// The record script is tested against a local bare repository standing in for origin.
func TestRecordScript(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	recordScriptInputs(t)
	out, err := exec.Command("bash", filepath.Join("..", "scripts", "record-release-test.sh")).CombinedOutput()
	if err != nil {
		t.Fatalf("record-release-test.sh failed: %v\n%s", err, out)
	}
}
