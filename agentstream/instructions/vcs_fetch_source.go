package instructions

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/runos-official/clusteragent/commons"
	"github.com/runos-official/clusteragent/datastore"
	"gopkg.in/yaml.v3"
)

// VcsFetchSourceRequest is the input for VCS_FETCH_SOURCE.
//
// Conductor mints credentials (e.g. a GitHub App installation token, a GitLab
// PAT) and embeds them into RepoCloneURL itself in the standard
// `https://<user>:<token>@host/path.git` form before sending. AuthHeader is
// reserved for providers where credentials must be passed via HTTP header
// rather than URL — currently unused; v1 only handles in-URL credentials.
//
// Branch is informational (recorded on the build job row for the console UI);
// the actual fetch is by SHA and depth=1, no branch involved.
//
// ConfigPath is the repo-relative path to the runos.yaml the cluster agent
// reads after cloning. Default `runos.yaml` (single-app repos at root).
// Monorepos pass a per-app path like `apps/billing/infra/runos-prod.yaml`.
// The directory of this path is also where the cluster agent looks for
// sibling `runos.service.*.yaml` files. Path traversal (../, absolute paths)
// is rejected; the resolved file must stay within the workdir.
type VcsFetchSourceRequest struct {
	OSID         string `json:"osid"`
	SHA          string `json:"sha"`
	RepoCloneURL string `json:"repoCloneUrl"`
	AuthHeader   string `json:"authHeader,omitempty"`
	Branch       string `json:"branch,omitempty"`
	ConfigPath   string `json:"configPath,omitempty"`
	// ConductorJobID (story 339) is Conductor's durable job-authority id
	// (handbook 949 C3's "job: jobId" stage authority: source_fetch) for
	// this VCS deploy — the durable Postgres jobs.id, a SIBLING of SHA,
	// never a repurposing of it. Conductor sends this unconditionally, for
	// legacy and human-initiated dispatches too (review finding 1397), so
	// its presence alone is NOT the authorization signal: see
	// AuthorizationClassification.
	ConductorJobID string `json:"conductorJobId,omitempty"`
	// AuthorizationClassification (story 339, review finding 1397) is the
	// EXPLICIT scoped/legacy signal, independent of ConductorJobID's
	// presence: "scoped" requires a well-formed ConductorJobID and
	// performs the source_fetch stage recheck; omitted or any other value
	// is an explicit legacy deploy and never performs a recheck, even
	// though ConductorJobID may still be present. There is no fallback in
	// either direction - a scoped classification with a missing or
	// malformed ConductorJobID refuses outright, it does not fall back to
	// legacy.
	AuthorizationClassification vcsAuthorizationClass `json:"authorizationClassification,omitempty"`
}

// VcsFetchSourceServiceYaml carries one runos.service.*.yaml file's contents
// back to the conductor for reconciliation.
type VcsFetchSourceServiceYaml struct {
	Filename       string `json:"filename"`
	ContentsBase64 string `json:"contentsBase64"`
}

// VcsFetchSourceResponse returns the manifests the conductor needs to
// reconcile (runos.yaml + every sibling runos.service.*.yaml of the
// configPath directory) plus a cache key the subsequent VCS_BUILD call
// references to find the cloned workdir on disk.
//
// ResolvedEnvVars / ResolvedSecretEnvVars carry the RESOLVED key/value
// contents of the committed env files the manifest references via `env:` /
// `secretEnv:`, read from the manifest's own directory in the checkout and
// dotenv-parsed here — the cluster agent is the only party with the checkout
// on a VCS deploy, and the conductor has no dotenv parser, so resolution
// lives on the side holding the file (the VCS analogue of what the CLI does
// locally). They mirror the customEnvVars / customSecretEnvVars the CLI
// sends on a CLI deploy: the conductor applies ResolvedEnvVars to the app
// ConfigMap and ResolvedSecretEnvVars to its Secret.
//
// PRESENT vs ABSENT is load-bearing, so these are pointers (not bare maps):
// an empty committed file MUST be distinguishable from "no `env:` key",
// otherwise the conductor can't tell "clear the env" from "preserve it".
//   - field OMITTED (nil) → the manifest has no env:/secretEnv: key → the
//     conductor PRESERVES the live ConfigMap/Secret, so env pushed via
//     `apps sync` / console between deploys is not wiped. The common case.
//   - field PRESENT (incl. {}) → the manifest names a file that exists → the
//     conductor APPLIES it (full replace of that ConfigMap/Secret, matching
//     CLI deploy semantics); an empty committed file legitimately clears it.
//
// A missing committed plain `env:` file FAILS the fetch (Success:false)
// rather than ship a half-state. A missing gitignored `secretEnv:` file is
// EXPECTED (VCS secrets are server-state managed), so it omits the secret
// field (→ preserve) and never fails. Contract agreed with the Conductor IA
// (TS-64 Q29).
type VcsFetchSourceResponse struct {
	Success               bool                        `json:"success"`
	WorkdirCacheKey       string                      `json:"workdirCacheKey,omitempty"`
	RunosYamlBase64       string                      `json:"runosYamlBase64,omitempty"`
	ServiceYamls          []VcsFetchSourceServiceYaml `json:"serviceYamls,omitempty"`
	ResolvedEnvVars       *map[string]string          `json:"resolvedEnvVars,omitempty"`
	ResolvedSecretEnvVars *map[string]string          `json:"resolvedSecretEnvVars,omitempty"`
	Message               string                      `json:"message,omitempty"`
}

const maxManifestFileSize = 1 * 1024 * 1024 // 1 MB cap per yaml file

// gitStepTimeout bounds each individual git invocation (clone, fetch, checkout)
// so a hung clone against an unreachable or slow remote can't pin a worker
// indefinitely. GIT_TERMINAL_PROMPT=0 already prevents stdin hangs on bad
// creds; this also covers a server that accepts the connection then stalls.
const gitStepTimeout = 5 * time.Minute

var serviceYamlNamePattern = regexp.MustCompile(`^runos\.service\.[^/\\]+\.yaml$`)

// gitSHAPattern accepts only a 7-64 char hex string: a (possibly abbreviated)
// git object id. req.SHA is passed positionally into `git fetch`/`git checkout`,
// so anything option-like (`--upload-pack=...`, a leading dash, a path) must be
// rejected before it ever reaches the command line.
var gitSHAPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)

// validateGitSHA rejects any SHA that is not a plain 7-64 char hex object id.
func validateGitSHA(sha string) error {
	if !gitSHAPattern.MatchString(sha) {
		return fmt.Errorf("invalid sha %q: must be 7-64 hex characters", sha)
	}
	return nil
}

// runosYamlBuildPaths is the minimal slice of runos.yaml the cluster agent
// reads to drive BuildKit. Anything else (replicas, env, etc.) is parsed by
// the conductor when it receives the base64'd yaml. Tags match the field
// names accepted by conductor's normalizeYaml so the same yaml works on
// both sides.
type runosYamlBuildPaths struct {
	SourceDir  string `yaml:"sourceDir"`
	Dockerfile string `yaml:"dockerfile"`
}

// VcsFetchSource handles the VCS_FETCH_SOURCE instruction.
//
// Sync request/response: clones the repo at the requested SHA into a
// workdir keyed by {osid, sha} in the in-memory cache, reads the committed
// runos.yaml at request.ConfigPath (default `runos.yaml`) plus every
// sibling runos.service.*.yaml, parses out the build context + Dockerfile
// location, and returns the yamls base64-encoded so conductor can run its
// existing reconciliation paths.
//
// The workdir is left on disk for the matching VCS_BUILD call to consume.
// The cache's TTL janitor cleans up abandoned entries after 30 minutes; an
// explicit cleanup happens after VCS_BUILD finishes regardless of outcome.
func VcsFetchSource(jsonB64 string) (string, string, error) {
	const replyType = "VCS_FETCH_SOURCE_RESPONSE"

	var req VcsFetchSourceRequest
	if err := commons.JsonB64Decode(jsonB64, &req); err != nil {
		log.Printf("VCS_FETCH_SOURCE: decode error: %v", err)
		return "", "", err
	}

	if req.OSID == "" || req.SHA == "" || req.RepoCloneURL == "" {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: "osid, sha, and repoCloneUrl are required",
		})
	}

	// Validate the SHA before it reaches any git invocation: it is passed
	// positionally into `git fetch`/`git checkout`, so an option-like value
	// (e.g. `--upload-pack=...`) would otherwise be interpreted as a flag.
	if err := validateGitSHA(req.SHA); err != nil {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: err.Error(),
		})
	}

	configPath := strings.TrimSpace(req.ConfigPath)
	if configPath == "" {
		configPath = "runos.yaml"
	}

	workdir := vcsWorkdirPathFor(req.OSID, req.SHA)

	// On any failure path after this point we remove the (possibly
	// partial) workdir so failed fetches don't leak scratch dirs that
	// could fill /tmp on a busy worker. The workdir path is unique per
	// call (random suffix in vcsWorkdirPathFor), so a concurrent fetch
	// for the same {osid, sha} cannot have its tree wiped here.
	fetchOK := false
	defer func() {
		if fetchOK {
			return
		}
		if err := os.RemoveAll(workdir); err != nil {
			log.Printf("VCS_FETCH_SOURCE: cleanup of failed workdir %s: %v", workdir, err)
		}
	}()

	if err := os.MkdirAll(filepath.Dir(workdir), 0o755); err != nil {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: fmt.Sprintf("could not create workdir parent: %v", err),
		})
	}

	// Story 339 / review finding 1397: classification is EXPLICIT, never
	// inferred from ConductorJobID's presence - Conductor sends that id
	// unconditionally, including for legacy and human-initiated deploys.
	// A scoped deploy with no well-formed id refuses outright, before the
	// clone, rather than falling back to legacy. An explicit legacy
	// deploy never performs the recheck, even if ConductorJobID happens
	// to be present.
	isScoped := req.AuthorizationClassification == datastore.AuthorizationScoped
	if isScoped {
		if !jobAuthorityIDPattern.MatchString(req.ConductorJobID) {
			log.Printf("VCS_FETCH_SOURCE: scoped deploy missing a valid durable job id for osid=%s sha=%s", req.OSID, req.SHA)
			return reply(replyType, VcsFetchSourceResponse{
				Success: false,
				Message: "source fetch refused",
			})
		}
		if err := requireJobStagePermit(context.Background(), req.ConductorJobID, StageSourceFetch); err != nil {
			log.Printf("VCS_FETCH_SOURCE: source_fetch stage recheck refused for osid=%s sha=%s: %v", req.OSID, req.SHA, err)
			return reply(replyType, VcsFetchSourceResponse{
				Success: false,
				Message: "source fetch refused",
			})
		}
	}

	if err := gitFetchSHA(req.RepoCloneURL, req.SHA, workdir); err != nil {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: err.Error(),
		})
	}

	// Resolve the yaml file path inside workdir, refusing anything that
	// escapes the clone (absolute paths, `..` past the workdir root).
	resolvedYamlPath, err := resolveInsideWorkdir(workdir, configPath)
	if err != nil {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: fmt.Sprintf("invalid configPath %q: %v", configPath, err),
		})
	}

	// configDir is where service yamls live and is the anchor for sourceDir. It
	// comes from the path as written, also when runos.yaml is a link.
	configDir := filepath.Dir(resolvedYamlPath)

	runosYaml, paths, err := readRunosYaml(resolvedYamlPath, workdir, configDir)
	if err != nil {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: fmt.Sprintf("read runos.yaml at %s: %v", configPath, err),
		})
	}

	serviceYamls, err := readSiblingServiceYamls(workdir, configDir)
	if err != nil {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: fmt.Sprintf("read service yamls in %s: %v", configDir, err),
		})
	}

	// Resolve the committed env files the manifest references, anchored at
	// the manifest's own directory (NOT the clone-root). A missing committed
	// plain-env file fails loud here rather than letting the app deploy with
	// empty env (the silent-allowlist-disable footgun this fixes).
	plainEnv, secretEnv, err := resolveManifestEnvVars(resolvedYamlPath, workdir, configDir)
	if err != nil {
		return reply(replyType, VcsFetchSourceResponse{
			Success: false,
			Message: fmt.Sprintf("resolve env files for %s: %v", configPath, err),
		})
	}

	// Review finding 1400: key the cache slot by the durable job id for a
	// scoped fetch, so two overlapping fetches for the same app+SHA under
	// DIFFERENT scoped jobs never collide. An explicit legacy fetch keeps
	// the historical osid:sha-only key (cacheJobID "") - there is no job
	// id to disambiguate legacy traffic by, and review finding 1397
	// requires ignoring any raw ConductorJobID Conductor sends alongside
	// a legacy classification rather than using it here.
	cacheJobID := ""
	if isScoped {
		cacheJobID = req.ConductorJobID
	}
	cacheKey := vcsWorkdirCacheKey(req.OSID, req.SHA, cacheJobID)

	vcsWorkdirCachePut(req.OSID, req.SHA, cacheJobID, VcsWorkdirBuildPaths{
		Workdir:                     workdir,
		ContextPath:                 paths.ContextPath,
		DockerfileDir:               paths.DockerfileDir,
		DockerfileFilename:          paths.DockerfileFilename,
		AuthorizationClassification: string(req.AuthorizationClassification),
		ConductorJobID:              cacheJobID,
	})

	// -1 = field omitted on the wire (conductor preserves live state); >=0 =
	// present (conductor applies, full replace), value is the key count.
	plainEnvKeys, secretEnvKeys := -1, -1
	if plainEnv != nil {
		plainEnvKeys = len(*plainEnv)
	}
	if secretEnv != nil {
		secretEnvKeys = len(*secretEnv)
	}
	log.Printf("VCS_FETCH_SOURCE: osid=%s sha=%s workdir=%s configPath=%s context=%s dockerfile=%s/%s manifests=%d plainEnvKeys=%d secretEnvKeys=%d (-1=omitted/preserve)",
		req.OSID, req.SHA, workdir, configPath, paths.ContextPath, paths.DockerfileDir, paths.DockerfileFilename, len(serviceYamls), plainEnvKeys, secretEnvKeys)

	fetchOK = true
	return reply(replyType, VcsFetchSourceResponse{
		Success:               true,
		WorkdirCacheKey:       cacheKey,
		RunosYamlBase64:       runosYaml,
		ServiceYamls:          serviceYamls,
		ResolvedEnvVars:       plainEnv,
		ResolvedSecretEnvVars: secretEnv,
	})
}

// isPublicGitHub reports whether repoURL names https://github.com itself.
func isPublicGitHub(repoURL string) bool {
	u, err := url.Parse(repoURL)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com")
}

// gitFetchSHA performs the three-step shallow checkout used for VCS deploys.
// Errors are returned with stderr included so conductor surfaces actionable
// messages rather than `exit status 128`.
//
// The checkout is the build context, so the login never becomes part of it: git
// knows the repository by its address, and the environment of these commands gives
// the login (cloneLogin).
func gitFetchSHA(authedURL, sha, workdir string) error {
	address, login, loginEnv, err := cloneLogin(authedURL)
	if err != nil {
		return err
	}
	steps := [][]string{
		{"git", "clone", "--depth=1", "--no-checkout", address, workdir},
		{"git", "-C", workdir, "fetch", "--depth=1", "origin", sha},
		// `<sha> --` (commit-ish, then the option/pathspec terminator) is the
		// correct disambiguation. `checkout -- <sha>` would treat the sha as a
		// pathspec and fail. Combined with validateGitSHA, the sha can never be
		// parsed as an option.
		{"git", "-C", workdir, "checkout", sha, "--"},
	}

	env := append(os.Environ(),
		// Disable interactive prompts; if creds in the URL fail we want
		// a fast hard error, not a hung process waiting on stdin.
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=/bin/true",
	)
	env = append(env, loginEnv...)
	// The pod tries each DNS search domain before the name itself. One domain
	// whose DNS server answers with an error ends the lookup there, and git
	// says that it cannot resolve github.com. With this option git asks for the
	// name first. A private host can need the search domains, and an option
	// that the pod has already stays.
	if isPublicGitHub(authedURL) && os.Getenv("RES_OPTIONS") == "" {
		env = append(env, "RES_OPTIONS=ndots:1")
	}

	for _, args := range steps {
		// Each git step gets its own timeout via CommandContext so a hung
		// network op (slow/unreachable remote that accepts the TCP connection
		// then stalls) is killed instead of pinning the worker forever.
		ctx, cancel := context.WithTimeout(context.Background(), gitStepTimeout)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			// Strip the URL from any error string so embedded creds don't
			// land in conductor logs / job state. git leaves the login out
			// of its messages, but redact just in case it ever decides to
			// echo it.
			msg := strings.ReplaceAll(string(out), authedURL, "<repoUrl>")
			if login != "" {
				msg = strings.ReplaceAll(msg, login, "<login>")
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return fmt.Errorf("git %s timed out after %s: %s", args[1], gitStepTimeout, strings.TrimSpace(msg))
			}
			return fmt.Errorf("git %s failed: %s", args[1], strings.TrimSpace(msg))
		}
	}

	return nil
}

// cloneLogin splits the login off an http(s) clone URL. address is the URL without
// it, login is its text as the URL has it, and env makes git add it to each request
// for that address. Any other URL has no secret in it and comes back as it is.
func cloneLogin(raw string) (address, login string, env []string, err error) {
	scheme, rest, _ := strings.Cut(raw, "://")
	if scheme = strings.ToLower(scheme); scheme != "http" && scheme != "https" {
		return raw, "", nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", nil, errors.New("the address of the repository is not a valid URL") // err would quote the login
	}
	if u.User == nil {
		return raw, "", nil, nil
	}
	u.User = nil
	host, _, _ := strings.Cut(rest, "/")
	return u.String(), host[:strings.LastIndex(host, "@")], []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url." + raw + ".insteadOf",
		"GIT_CONFIG_VALUE_0=" + u.String(),
	}, nil
}

// readRunosYaml reads, base64-encodes, and parses the runos.yaml at
// resolvedPath. Returns the encoded contents plus the resolved BuildKit
// paths (context dir, Dockerfile dir, Dockerfile filename) anchored under
// workdir. Missing or empty yaml is OK — VCS_BUILD just falls back to the
// repo-root + Dockerfile defaults.
func readRunosYaml(resolvedPath, workdir, configDir string) (string, VcsWorkdirBuildPaths, error) {
	defaults := VcsWorkdirBuildPaths{
		Workdir:            workdir,
		ContextPath:        workdir,
		DockerfileDir:      workdir,
		DockerfileFilename: "Dockerfile",
	}

	realPath, err := realInsideWorkdir(workdir, resolvedPath)
	if err != nil {
		return "", VcsWorkdirBuildPaths{}, err
	}
	info, err := os.Stat(realPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Hard-fail rather than silently building against repo root +
			// Dockerfile. The earlier behaviour was a footgun: monorepo
			// yamls that lived in subdirectories would be ignored, the
			// build would run with the wrong context, and BuildKit would
			// fail later with "open Dockerfile: no such file or directory"
			// without it being obvious that the cluster agent never read
			// the user's manifest. Failing here surfaces the real cause.
			rel, _ := filepath.Rel(workdir, resolvedPath)
			if rel == "" {
				rel = resolvedPath
			}
			return "", VcsWorkdirBuildPaths{}, fmt.Errorf(
				"runos.yaml not found at %s in the committed tree at this SHA. "+
					"If your repo lives in a monorepo subdirectory, set configPath on the app to point at the per-app yaml "+
					"(e.g. `apps/billing/runos.yaml`); otherwise verify that runos.yaml is committed at the repo root",
				rel,
			)
		}
		return "", VcsWorkdirBuildPaths{}, err
	}
	if info.Size() > maxManifestFileSize {
		return "", VcsWorkdirBuildPaths{}, fmt.Errorf("runos.yaml exceeds %d byte limit", maxManifestFileSize)
	}

	bytes, err := os.ReadFile(realPath)
	if err != nil {
		return "", VcsWorkdirBuildPaths{}, err
	}
	encoded := base64.StdEncoding.EncodeToString(bytes)

	var parsed runosYamlBuildPaths
	if err := yaml.Unmarshal(bytes, &parsed); err != nil {
		// We only need sourceDir + dockerfile out of the yaml; if it doesn't
		// parse as a yaml document at all, treat it as "use defaults" and
		// surface the encoded yaml back to conductor where the full parse
		// happens. The deploy will fail there with a richer error.
		log.Printf("VCS_FETCH_SOURCE: runos.yaml minimal parse failed (%v); falling back to defaults", err)
		return encoded, defaults, nil
	}

	// Resolve sourceDir relative to the yaml's directory.
	sourceDir := strings.TrimSpace(parsed.SourceDir)
	if sourceDir == "" {
		sourceDir = "."
	}
	contextPath, err := resolveInsideWorkdir(workdir, filepath.Join(relTo(workdir, configDir), sourceDir))
	if err != nil {
		return encoded, VcsWorkdirBuildPaths{}, fmt.Errorf("invalid sourceDir %q: %v", sourceDir, err)
	}

	// Resolve dockerfile relative to the build context. A bare filename like
	// "Dockerfile.prod" stays in contextPath; a path like "docker/Dockerfile"
	// puts the dockerfile dir at contextPath/docker.
	dockerfileRel := strings.TrimSpace(parsed.Dockerfile)
	if dockerfileRel == "" {
		dockerfileRel = "Dockerfile"
	}
	dockerfileFull, err := resolveInsideWorkdir(workdir, filepath.Join(relTo(workdir, contextPath), dockerfileRel))
	if err != nil {
		return encoded, VcsWorkdirBuildPaths{}, fmt.Errorf("invalid dockerfile %q: %v", dockerfileRel, err)
	}

	// BuildKit gets the two folders with every link in them followed. The
	// Dockerfile keeps its own name, because BuildKit looks for
	// `<name>.dockerignore` beside it.
	realContext, err := realInsideWorkdir(workdir, contextPath)
	if err != nil {
		return encoded, VcsWorkdirBuildPaths{}, fmt.Errorf("invalid sourceDir %q: %v", sourceDir, err)
	}
	if _, err := realInsideWorkdir(workdir, dockerfileFull); err != nil {
		return encoded, VcsWorkdirBuildPaths{}, fmt.Errorf("invalid dockerfile %q: %v", dockerfileRel, err)
	}
	realDockerfileDir, err := realInsideWorkdir(workdir, filepath.Dir(dockerfileFull))
	if err != nil {
		return encoded, VcsWorkdirBuildPaths{}, fmt.Errorf("invalid dockerfile %q: %v", dockerfileRel, err)
	}

	return encoded, VcsWorkdirBuildPaths{
		Workdir:            workdir,
		ContextPath:        realContext,
		DockerfileDir:      realDockerfileDir,
		DockerfileFilename: filepath.Base(dockerfileFull),
	}, nil
}

// readSiblingServiceYamls reads every runos.service.*.yaml in configDir.
// Files past `maxManifestFileSize` are rejected so a malicious or accidental
// giant yaml can't blow up the gRPC response.
func readSiblingServiceYamls(workdir, configDir string) ([]VcsFetchSourceServiceYaml, error) {
	realDir, err := realInsideWorkdir(workdir, configDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(realDir)
	if err != nil {
		// configDir must exist (it's the directory of the resolved yaml
		// path), so a read error here is a real problem.
		return nil, err
	}

	var services []VcsFetchSourceServiceYaml
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !serviceYamlNamePattern.MatchString(name) {
			continue
		}

		realPath, err := realInsideWorkdir(workdir, filepath.Join(realDir, name))
		if err != nil {
			return nil, fmt.Errorf("invalid service file %s: %w", name, err)
		}
		info, err := os.Stat(realPath)
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", name, err)
		}
		if info.Size() > maxManifestFileSize {
			return nil, fmt.Errorf("%s exceeds %d byte limit", name, maxManifestFileSize)
		}

		bytes, err := os.ReadFile(realPath)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		services = append(services, VcsFetchSourceServiceYaml{
			Filename:       name,
			ContentsBase64: base64.StdEncoding.EncodeToString(bytes),
		})
	}

	return services, nil
}

// runosYamlEnvRefs is the slice of runos.yaml the cluster agent reads to
// locate the env files the manifest references. Both fields are FILENAMES
// (paths relative to the manifest's directory), matching the CLI's
// DeployConfig.Env / .SecretEnv so a yaml is interpreted identically on both
// deploy paths.
type runosYamlEnvRefs struct {
	Env       string `yaml:"env"`
	SecretEnv string `yaml:"secretEnv"`
}

// resolveManifestEnvVars reads the env: / secretEnv: references from the
// committed runos.yaml at resolvedYamlPath and returns the resolved
// key/value maps the conductor reconciles into the app's ConfigMap (plain)
// and Secret (secret). Both refs resolve relative to the manifest's own
// directory (configDir), NOT the repo clone-root — resolving against the
// clone-root is the bug this fixes: a monorepo-subdir app loaded EMPTY env
// (dropping ALLOWED_CIDRS and silently disabling its in-app IP allowlist).
//
// The return is a POINTER per side so the conductor can tell apart "no env:
// key → preserve live state" (nil) from "committed file present but empty →
// apply, clearing it" (non-nil &{}). See VcsFetchSourceResponse.
//
// Plain env (`env:`, committed to VCS): an explicit reference to a file
// missing from the checkout is an operator mistake (typo, wrong relative
// path); we FAIL LOUD rather than deploy empty, mirroring the CLI's
// VerifyExplicitEnvFiles. That is what surfaces the empty-allowlist footgun
// instead of hiding it.
//
// Secret env (`secretEnv:`, gitignored by convention): the secret file is
// NOT committed, so on a VCS checkout it is normally absent. Its absence is
// EXPECTED, not an error — VCS secrets are managed in server state
// (`runos apps secret-env-vars set`) and injected by the conductor, not read
// from the clone. A missing secret file therefore returns nil (omit field →
// preserve live Secret); we resolve+ship it only if it IS present in the
// checkout. Failing loud here would break every conventional VCS deploy.
func resolveManifestEnvVars(resolvedYamlPath, workdir, configDir string) (plain, secret *map[string]string, err error) {
	realPath, err := realInsideWorkdir(workdir, resolvedYamlPath)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(realPath)
	if err != nil {
		return nil, nil, err
	}
	var refs runosYamlEnvRefs
	if err := yaml.Unmarshal(data, &refs); err != nil {
		// A yaml that doesn't parse is surfaced to the conductor by
		// readRunosYaml (which runs first); env resolution just no-ops.
		return nil, nil, nil
	}

	plain, err = readEnvFileRef(strings.TrimSpace(refs.Env), workdir, configDir, true)
	if err != nil {
		return nil, nil, err
	}
	secret, err = readEnvFileRef(strings.TrimSpace(refs.SecretEnv), workdir, configDir, false)
	if err != nil {
		return nil, nil, err
	}
	return plain, secret, nil
}

// readEnvFileRef resolves one env-file reference relative to configDir,
// confined to the clone (workdir), reads it, and dotenv-parses it into a
// key/value map. Returns a pointer so a present-but-empty file (non-nil
// &{}) is distinguishable from an absent ref (nil → conductor preserves live
// state). An empty ref returns (nil, nil). failOnMissing chooses the
// missing-file policy: true for the committed plain-env file (a missing
// explicit reference is an operator error → fail loud), false for the
// gitignored secret-env file (expected absence on a checkout → nil/preserve).
func readEnvFileRef(ref, workdir, configDir string, failOnMissing bool) (*map[string]string, error) {
	if ref == "" {
		return nil, nil
	}
	// Anchor the ref at the manifest's directory and confine the result to
	// the clone, reusing the same traversal guard as sourceDir / service
	// yamls. An interior `..` that stays inside the repo (a shared env file
	// at a parent path) is allowed; an escape to the worker FS is rejected.
	rel := filepath.Join(relTo(workdir, configDir), ref)
	resolved, err := resolveInsideWorkdir(workdir, rel)
	if err != nil {
		return nil, fmt.Errorf("invalid env file ref %q: %v", ref, err)
	}
	realPath, err := realInsideWorkdir(workdir, resolved)
	if err != nil {
		return nil, fmt.Errorf("invalid env file ref %q: %v", ref, err)
	}

	info, err := os.Stat(realPath)
	if err != nil {
		if os.IsNotExist(err) {
			if failOnMissing {
				shown, relErr := filepath.Rel(workdir, resolved)
				if relErr != nil {
					shown = ref
				}
				return nil, fmt.Errorf(
					"env file %q referenced by runos.yaml is not committed at this SHA (looked at %q). "+
						"Commit the file, or drop the `env:` field if the app needs no plain env vars — "+
						"deploying with empty env would silently drop config like ALLOWED_CIDRS",
					ref, shown,
				)
			}
			// Secret-env (gitignored) absence is expected on a VCS checkout.
			return nil, nil
		}
		return nil, err
	}
	if info.Size() > maxManifestFileSize {
		return nil, fmt.Errorf("env file %q exceeds %d byte limit", ref, maxManifestFileSize)
	}

	data, err := os.ReadFile(realPath)
	if err != nil {
		return nil, fmt.Errorf("read env file %q: %w", ref, err)
	}
	parsed := parseDotenv(data)
	if err := validateDotenvValues(parsed); err != nil {
		return nil, fmt.Errorf("env file %q: %w", ref, err)
	}
	// Non-nil pointer even when parsed is empty: a present-but-empty committed
	// file means "apply, clearing this ConfigMap/Secret", distinct from an
	// absent ref (nil → preserve live state).
	return &parsed, nil
}

// resolveInsideWorkdir cleans rel against workdir and refuses any result
// that escapes the workdir tree. Returns the absolute path on success.
// Reject absolute paths in `rel` outright — the contract is "everything is
// repo-relative."
func resolveInsideWorkdir(workdir, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("absolute paths not allowed")
	}
	cleaned := filepath.Clean(filepath.Join(workdir, rel))
	cleanedWorkdir := filepath.Clean(workdir)
	if cleaned != cleanedWorkdir && !strings.HasPrefix(cleaned, cleanedWorkdir+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes workdir")
	}
	return cleaned, nil
}

// realInsideWorkdir follows every link in path, which resolveInsideWorkdir
// returned, and refuses a result outside workdir. Links inside a repository are
// normal. The caller reads and hands on only the path it returns, never the one
// it gave. A path that names nothing resolves as far as it exists, so the caller
// still sees that the file is not there.
func realInsideWorkdir(workdir, path string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		return "", err
	}
	resolved, err := evalExisting(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(realRoot, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("path leads out of the repository")
	}
	return filepath.Join(workdir, rel), nil
}

// evalExisting is filepath.EvalSymlinks for a path whose last parts can be missing.
func evalExisting(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil || !errors.Is(err, fs.ErrNotExist) || filepath.Dir(path) == path {
		return resolved, err
	}
	dir, err := evalExisting(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(path)), nil
}

// relTo returns child relative to parent, or the cleaned child path if rel
// fails (defensive — callers always pass paths produced by resolveInsideWorkdir
// so this should never trip).
func relTo(parent, child string) string {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return filepath.Clean(child)
	}
	return rel
}

// reply is a tiny helper that returns the (replyType, encoded-response, err)
// tuple the agent stream expects, collapsing the boilerplate of the b64
// encode at every error branch.
func reply(replyType string, payload VcsFetchSourceResponse) (string, string, error) {
	encoded, err := commons.JsonB64Encode(payload)
	if err != nil {
		return "", "", err
	}
	return replyType, encoded, nil
}
