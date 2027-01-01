# Changelog

All notable changes to the RunOS Cluster Agent are documented here. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

The release pipeline extracts the section matching the pushed tag (`## vX.Y.Z`)
as the GitHub release notes, so every released version needs a section here.
Write a change under the section of the next version (create it when it is
missing). `## Unreleased` is not a section that the release can cut.

## v1.4.4

### Fixed

- After a certificate renewal the control stream moves to the new certificate by
  itself, at a moment without running work. The agent opens the new stream first and
  leaves the old one only after the server answered on the new one, so a refused
  certificate does not cost the connection. Before, the open stream stayed on the
  old certificate until something else ended it.
  A move that waits says why in the log after 10 minutes and then each hour.
- The agent uses the newest certificate of its cluster, also when another agent pod
  renewed it during an update. It looks into the Secret `cluster-agent-tls` before
  each connection and before each renewal, and each minute in the first 10 minutes
  after its start. It takes only a newer certificate for the same agent that is valid
  and that its present CA signed.
- The agent does not write over a newer certificate in that Secret. A pod that was
  replaced or that stops still stores a certificate that only it has.

## v1.4.4-rc.2

This hidden release candidate is for final verification. It has the same cluster
agent code as v1.4.4.

## v1.4.4-rc.1

This hidden release candidate was for verification. v1.4.4 has more changes than it.

## v1.4.3

### Changed

- The source archive of an app holds regular files and folders only, and no
  hidden files except `.dockerignore`, as `runos deploy` sends them. The build
  context of an image holds regular files and folders only, as
  `runos services harbor build-image` sends it.

## v1.4.3-rc.1

This hidden release candidate is for final verification. It has the same cluster
agent code as v1.4.3.

## v1.4.2

### Fixed

- A reply that arrived at the moment the control stream closed could write to
  a waiter that was already closed. The agent caught the panic, but logged a
  stack trace and sent a stray error.
- A message that waits behind a stalled one is no longer sent after its deadline
  or on a stream that ended, and a stalled stream no longer holds up the stream
  that replaces it. A reply that comes after the deadline of its request is
  refused.
- A deployment from a repository on `github.com` asks for that name before the
  DNS search domains of the pod. A search domain whose DNS server answers with an
  error no longer stops the clone. Other hosts keep the DNS settings of the pod.
- The download of a stored source archive no longer uses up its single-use token
  when the cluster API fails before the download starts.
- The read-only role of the assistant no longer has `nodes/proxy`, which
  reached every read endpoint of each kubelet. `kubectl top` works as before; a
  raw read below `/api/v1/nodes/<name>/proxy/` is refused. The agent updates the
  role of an existing cluster when it starts.
- The helper pod of the assistant moves with the other pods when its node is
  drained, and the next question makes a new one, also after its node shut down.
  The agent deletes the pod after 15 minutes without use, also when the agent
  restarted in between.
- A scoped upload token request without `durableJobId` is refused with that
  reason instead of "Failed to store token".
- The pod log records names, codes and sizes, and no content. A build is logged
  with the names of its build arguments and the size of its output; the output
  stays in the build log of the job, which also shows build arguments by name
  only. A database statement is logged without its values, a database error with
  its code, a refused write with its reason, and a URL without its user and query.
  The replies to the control plane are unchanged.
- A certificate renewal that ends without a clear answer is tried again after
  about 30 seconds, then with growing pauses up to an hour. Before, the next try
  came a day later, and the old certificate could end first. A renewed
  certificate that could not be stored is written again each minute. A clear refusal
  waits for the daily check, as before.
- A scoped upload token whose authorization expires at a fraction finer than a
  microsecond works. Before, the agent created it and then refused every use.
- `runos deploy` accepts an archive that writes a file through a chain of 11 to 40
  symlinks. An archive with a symlink that has no target is refused before the
  upload token is used. Before, the build failed later and the token was gone.
- A token request for an image build that names an empty Harbor is refused also
  when the field name has another letter case.
- The Helm chart has no default image tag. An install without `image.tag` stops and
  names the setting. Before, it used `latest`, so a pod restart could change the
  version. The published manifest names its version, as before.
- An answer of a service that is too large for the control stream, about 12 MiB of
  text, is refused with its size. Before, the agent copied it several times, up to
  1 GiB of memory, then the server ended the stream and every other request on it
  failed. The same limit holds for every reply of the agent.

### Security

- The masking of sensitive values in the build log and the pod log is improved.
- The agent builds with Go 1.26.12 instead of Go 1.26.11, and golang.org/x/net
  moves from v0.60.0 to v0.64.0 (GO-2026-7037, GO-2026-7039, GO-2026-7049,
  GO-2026-7051, GO-2026-7052).
- OpenTelemetry (otel, otel/sdk, otel/trace and otel/metric) moves from v1.45.0 to
  v1.47.0 (GO-2026-6974, GO-2026-6975).

## v1.4.2-rc.4

This hidden release candidate is for final verification. It has the same cluster
agent code as v1.4.2-rc.3. Only a test of the release script changed.

## v1.4.2-rc.3

This hidden release candidate is for final verification. It has the same cluster
agent code as v1.4.2. Since v1.4.2-rc.2: the masking of sensitive values in the
build log and the pod log is improved.

## v1.4.2-rc.2

This hidden release candidate is for final verification. Since v1.4.2-rc.1: the
helper pod of the assistant moves with its node and goes when it is idle, a message
that waits ends with its deadline, an answer too large for the control stream fails
its own request only, a deployment asks for `github.com` before the DNS search
domains, and the checks of upload tokens, source archives and the image tag of the
Helm chart are corrected.

## v1.4.2-rc.1

This hidden release candidate is for final verification. It has the same cluster
agent code as v1.4.2: a certificate renewal that ends without a clear answer is
tried again after about 30 seconds, the pod log holds names, codes and sizes
instead of content, and the agent builds with Go 1.26.12, golang.org/x/net v0.64.0
and OpenTelemetry v1.47.0.

## v1.4.1

### Changed

- `scripts/release.sh --check` with no version runs the leak and scannability
  checks, build, vet, and race tests on the current checkout. Pass a version
  with `--check` to run the release preflight and the same code checks.

## v1.4.1-rc.2

This hidden release candidate is cut from the release commit for final verification. It includes the same cluster agent code as v1.4.1.

## v1.4.0

This release lets the cluster agent roll out with no gap. During an update the new agent pod starts beside the old one and takes the control connection before the old pod stops. Conductor uses a rolling update only between agents at v1.4.0 or newer. The first update from an older agent still replaces the pod in place, and every later update rolls.

### Added

- **The agent steps aside for a newer pod of its own Deployment.** When a newer pod holds the control connection, the older agent stops reconnecting, reports not Ready, skips certificate renewal and keeps its running builds until the drain. It reconnects when no newer pod has held the connection for one minute.
- **A new `/readyz` endpoint on the `:8080` listener.** It reports Ready after the first answered heartbeat, while the agent is not displaced or draining and the HTTPS webhook accepts connections. `/health` is unchanged.
- **A new `siblings` package reads the agent pods of the Deployment.**

### Changed

- **The startup build cleanup waits until no other agent pod runs** (at most 38 minutes), so the build pods of a draining agent are not removed as orphans.

## v1.4.0-rc.2

This hidden release candidate is cut from the release commit for final verification. It includes the same cluster agent code as v1.4.0-rc.1.

## v1.4.0-rc.1

This hidden release candidate lets the cluster agent roll out with no gap. Conductor uses a rolling update only for an agent at v1.4.0 or newer, so older agents keep the Recreate strategy.

### Added

- The agent steps aside when a newer pod of its own Deployment holds the connection. It stops reconnecting, reports not Ready, skips certificate renewal and keeps its running builds until the drain. It reconnects when no newer pod has held the connection for one minute.
- A new `/readyz` endpoint on the `:8080` listener. It reports Ready after the first answered heartbeat, while the agent is not displaced or draining and the HTTPS webhook accepts connections. `/health` is unchanged.
- A new `siblings` package reads the agent pods of the Deployment.

### Changed

- The startup build cleanup waits until no other agent pod runs (at most 38 minutes), so the build pods of a draining agent are not removed as orphans.

## v1.3.0

This release adds the cluster agent's part of scoped machine credentials. A deployment that starts with a scoped credential is bound to that credential's authority for its whole life, and the agent asks again before each later stage. It needs the Conductor and Nodeward releases of the same work.

### Added
- **A scoped upload carries its authority with it.** The agent stores the authority binding of a scoped upload, and enforces the upload's purpose and the expiry of the binding.
- **The agent asks again before it keeps an archive.** Before it persists an uploaded archive, the agent rechecks that the scoped authority still holds. A credential that was revoked or narrowed after the upload started stops here.
- **The agent asks again before each queued build stage.** A build that waits in the queue is rechecked when it starts, not only when it was accepted.
- **The control connection reports which scoped deployment instructions the agent supports.**

### Changed
- **Each agent stream has one lifetime.** A recheck permit belongs to the stream that granted it. A permit from a stream that closed or was replaced is refused, so an upload cannot continue on authority from a connection that is gone.
- **A refused upload records its failure before the token is claimed**, and a late refusal cannot overwrite the result of the upload that won.
- **The Dockerfile target check and the extraction agree.** The check before the token claim and the later extraction use the same rules for path components, symlinks and entry order, so a build context is not refused at one step and accepted at the other.
- **The agent confirms the exact scope and expiry it saved for a scoped upload**, and refuses unknown authorization classes and scoped instructions with missing bindings.
- **A scoped deployment reports success after Kubernetes accepts the authorized image update.** Each retry obtains a fresh deployment permit.
- **Scoped mutations use versioned instructions and a matching upload acknowledgement.** A stored scoped upload can only be consumed by an agent that understands its generation.

### Fixed
- **The agent verifies the Kubernetes app name against its canonical app ID and namespace** when an upload token is created and when it is consumed.

### Security
- **The agent builds with Go 1.26.11 instead of Go 1.26.10.** Go 1.26.11 fixes GO-2026-6859, a race in net/http that can crash an HTTP/1 server, which govulncheck reported as reachable from this code. The go.mod toolchain line and the build image (golang:1.26.11-alpine3.23, pinned by digest) move together.
- **The public-repo secret gates recognise the Account API Key and Roid's OAuth client-secret shape.** `make leakcheck` and the release sensitivity scan flag both, alongside the personal access token shape.

### Known limit
- When the shared build configuration names one registry and its credentials name another, and both stay that way, the agent cannot tell. A build-image upload could then push to a registry that was not the one verified. This needs a change on the control plane and is tracked for a later release.

## v1.3.0-rc.10

This hidden release candidate is cut from the release commit for final verification. It includes the same cluster agent code as v1.3.0-rc.9.

## v1.3.0-rc.9

This hidden release candidate republishes the scoped upload validation from
v1.3.0-rc.8 for integrated verification. It includes the same cluster agent code.

## v1.3.0-rc.8

This hidden release candidate makes scoped upload validation match Conductor's app identity.

### Fixed

- The agent verifies the Kubernetes app name against its canonical app ID and namespace at upload token creation and consumption.

## v1.3.0-rc.7

This hidden release candidate binds scoped deployments to the corrected agent generation.

### Changed

- Scoped mutations use versioned instructions and a matching upload acknowledgement.
- Stored scoped uploads can only be consumed by an agent that understands their generation. Remint previously issued scoped uploads.

## v1.3.0-rc.6

This hidden release candidate corrects the order of scoped rollout checks.

### Changed

- Scoped deployments report success after Kubernetes accepts the authorized image update.
- Each retry obtains a fresh deployment permit. The control connection advertises the corrected capability generation.

## v1.3.0-rc.5

This hidden release candidate prepares the cluster agent for scoped deployments.

### Changed

- The agent confirms the exact scope and expiry it saved for a scoped upload.
- The active control connection reports which scoped deployment instructions it supports.
- The agent refuses unknown authorization classes and scoped instructions with missing bindings.

## v1.3.0-rc.4

### Changed
- No code change from v1.3.0-rc.2. This candidate exists because the release pipeline recorded the v1.3.0-rc.2 run as failed although its release workflow succeeded, and the pipeline does not reuse a version.

## v1.3.0-rc.2

### Security
- **The public-repo secret gates now recognise the Account API Key and Roid's OAuth client-secret shape.** `make leakcheck` and the release sensitivity scan both flag `runos_key_<id>.<secret>` and `cs_<43-char-secret>`, alongside the existing `runos_pat_<id>.<secret>`. The `runos_pat_`/`runos_key_` pattern also widens to match the new canonical-UUID credential id, which the previous pattern could not cross.

## v1.3.0-rc.1

This hidden release candidate adds the cluster agent's part of scoped machine credentials. A deployment that starts with a scoped credential is now bound to that credential's authority for its whole life, and the agent asks again before each later stage. It needs the Conductor and Nodeward releases of the same work.

### Added
- **A scoped upload carries its authority with it.** The agent stores the authority binding of a scoped upload, and enforces the upload's purpose and the expiry of the binding.
- **The agent asks again before it keeps an archive.** Before it persists an uploaded archive, the agent rechecks that the scoped authority still holds. A credential that was revoked or narrowed after the upload started stops here.
- **The agent asks again before each queued build stage.** A build that waits in the queue is rechecked when it starts, not only when it was accepted.

### Changed
- **Each agent stream has one lifetime.** A recheck permit belongs to the stream that granted it. A permit from a stream that closed or was replaced is refused, so an upload cannot continue on authority from a connection that is gone.
- **A refused upload records its failure before the token is claimed**, and a late refusal cannot overwrite the result of the upload that won.
- **The Dockerfile target check and the extraction agree.** The check before the token claim and the later extraction use the same rules for path components, symlinks and entry order, so a build context is not refused at one step and accepted at the other.

### Known limit
- When the shared build configuration names one registry and its credentials name another, and both stay that way, the agent cannot tell. A build-image upload could then push to a registry that was not the one verified. This needs a change on the control plane and is tracked for a later release.

## v1.2.5

No change to the agent's behaviour. This release carries the release tooling into the published history, so the prod record (main) matches dev. The same commit shipped as the hidden release candidate v1.2.5-rc.1.

### Changed
- A final is cut only from the commit that shipped as the validated release candidate, and it fast-forwards main, the prod record. The retired deployed/prod record is gone.
- A pre-push hook stops a push that adds an internal identifier or a credential.

## v1.2.5-rc.1

This hidden release candidate carries release tooling only: the final must come from this candidate's commit, main is the prod record, and a pre-push hook stops a push that adds an internal identifier or a credential. The agent's behaviour does not change.

## v1.2.4

This is a security release. It closes three findings from a security pass, moves the build to a supported Go release and moves dependencies with known, reachable vulnerabilities to fixed releases. It needs no control-plane change. The same build shipped earlier as the hidden release candidate v1.2.4-rc.3.

### Security
- **The runtime image moves from Alpine 3.18, which is end of life, to Alpine 3.22, pinned by digest (FCR 1653).** The image now carries brotli-libs 1.1.1-r0, curl 8.14.1 and git 2.49.1.
- **`/health` answers `OK` and nothing else (FCR 1630).** It no longer tells callers whether the control link is up. The upload listener, which the public ingress publishes, does not serve `/health` and answers 404. The kubelet probes use `/healthz` on the HTTPS port and are not affected.
- **The agent builds with Go 1.26.10 instead of Go 1.25.5 (FCR 1654).** Go 1.26.10 carries the standard-library fixes, including the HTTP/2 SETTINGS denial of service (CVE-2026-78669).
- **Vulnerable modules move to fixed releases (FCR 1671).** golang.org/x/net to v0.60.0, google.golang.org/grpc to v1.83.2, the OpenTelemetry SDK and OTLP trace exporters to v1.45.0, oras-go to v2.6.2, pgx to v5.9.2, moby/spdystream to v0.5.1, gorilla/websocket to v1.5.3 and golang.org/x/text to v0.42.0. go.mod declares go 1.26.0. govulncheck reports no findings in source or in the built binary.

### Fixed
- **A tarball with a file over the 500 MiB per-file limit is refused (FCR 1631).** The upload answers 413 with the entry name, its size and the limit, the build record carries the same message, and no file is written.

## v1.2.4-rc.3

This hidden release candidate moves dependencies with known, reachable vulnerabilities to fixed releases (FCR 1671).

### Security
- **Vulnerable modules move to fixed releases.** golang.org/x/net v0.38.0 to
  v0.60.0, google.golang.org/grpc v1.66.3 to v1.83.2, the OpenTelemetry SDK and
  OTLP trace exporters v1.26.0 to v1.45.0, oras-go v2.6.0 to v2.6.2, pgx v5.6.0
  to v5.9.2, moby/spdystream v0.2.0 to v0.5.1, gorilla/websocket v1.5.1 to
  v1.5.3 and golang.org/x/text to v0.42.0. grpc 1.83 needs Go 1.26 language
  mode, so go.mod declares go 1.26.0. govulncheck: 23 findings before, none
  after, in source and in the built binary.

## v1.2.4-rc.2

This hidden release candidate moves the build to a supported Go release.

### Security
- **The agent builds with Go 1.26.10 instead of Go 1.25.5 (FCR 1654).** The
  1.2.4-rc.1 image carried a binary built with go1.25.5, a line without
  security fixes. go.mod gains a toolchain line and the build image moves to
  golang:1.26.10-alpine3.23, pinned by digest. 1.26.10 carries the
  standard-library fixes, including the HTTP/2 SETTINGS denial of service
  (CVE-2026-78669). govulncheck: 31 standard-library findings before, none
  after. The module findings that remain are tracked separately.

## v1.2.4-rc.1

This hidden release candidate closes three findings from a security pass. It needs no control-plane change.

### Security
- **The runtime image moves from Alpine 3.18, which is end of life, to Alpine
  3.22, pinned by digest (FCR 1653).** curl and git pull in brotli-libs: 3.18
  ships 1.0.9, which has a known flaw, and 3.22 ships 1.1.1-r0. git asks
  servers for brotli (`Accept-Encoding: deflate, gzip, br`, measured in the
  1.2.3 image), so a clone from a server the user picks decodes brotli. The
  new image reports brotli-libs 1.1.1-r0, curl 8.14.1 and git 2.49.1.
- **`/health` no longer tells callers whether the control link is up (FCR
  1630).** It answers `OK` and nothing else. The upload listener, which the
  public ingress publishes, no longer serves `/health` at all and answers
  404. No probe or platform component reads either endpoint: the kubelet
  probes use `/healthz` on the HTTPS port.

### Fixed
- **A tarball with a file over the 500 MiB per-file limit is refused (FCR
  1631).** Before, the entry was cut at the limit and written, extraction
  reported success, and the build failed later for an unrelated reason. Now
  the upload answers 413 with the entry name, its size and the limit, the
  build record carries the same message, and no file is written. Extraction
  refuses such an entry the same way.

## v1.2.3

This release hardens gateway connections and certificate issuance. The same build shipped earlier as the hidden release candidate v1.2.3-rc.1. It remains compatible with older control-plane servers.

### Security
- **The agent refuses a server certificate that could be an agent certificate
  (T-50).** After the normal CA and server-name checks, the agent refuses a
  server leaf that has `ClientAuth` or any extension under `1.3.6.1.4.1.99999`.
  Nodeward's server certificate has neither, so it still passes. The agent logs
  one `ERROR refusing server certificate` line per refused handshake.
- **The agent makes its own private key (CSR issuance).** On first start and on
  each renewal, the agent makes an ECDSA P-256 key in the pod and sends only a
  certificate signing request, with a proof signed by the key of the leaf it
  connects with. A nodeward with CSR support answers with the certificate only,
  so the cluster agent key never leaves the cluster. The agent checks the
  certificate (its own key, client auth, not expired, signed by the CA) before
  it replaces the old credentials. An older nodeward ignores the new fields and
  answers with a key as before; the agent then stores that answer as today and
  logs `nodeward returned a legacy key; CSR not supported` once. An error never
  causes this fallback. A clock skew refusal is retried once with the server
  time. The key is stored as PKCS#8 in `cluster-agent-tls`.

### Changed
- **Reconnects are spread out.** After the control stream drops, the agent
  waits a random time between 0 and a cap, and the cap doubles from 1 s up to
  30 s. The schedule starts again only after a connection stayed up 60 s. The
  bootstrap retries use the same full jitter. A nodeward or nodehub restart no
  longer makes every agent reconnect in the same second. The agent also closes
  the old gRPC connection when it reconnects.

### Fixed
- **A dropped stream no longer leaves its heartbeat running.** Each stream now
  has its own context, and its heartbeat sends only on that stream. Before,
  when the stream dropped on a receive error, the old heartbeat went on to send
  on the next stream, so every nodeward or nodehub restart added one more
  heartbeat per agent until the agent restarted.
- **The gRPC retry policy now applies.** The old service config nested its
  keys under `serviceConfig`, which gRPC ignores. The new config retries
  `UNAVAILABLE` up to 4 attempts (0.5 s, doubling, at most 5 s) on the
  read-only methods `GetControlPlaneNodes` and `GetInstallVpnCommands` only.
  It never retries `RegenerateCertificate`, `GetClusterAgentCredentials` or
  any method that changes state.

### Added
- **Progress tags.** A streaming instruction whose payload has
  `"progressTags": true` tags each progress message `<instruction tag>/<n>`,
  counting from 1. Without the field the agent behaves as before. No cluster
  agent instruction streams progress yet; a new one registers in
  `instructions.StreamingMap`.

## v1.2.2

A restart of the agent no longer kills running builds, and a restart no longer leaves a build row open for ever.

### Fixed
- **The agent drains before it exits.** On SIGTERM the agent refuses new builds
  and one-shot runs ("draining"), keeps its stream to the conductor open, and
  waits for the running ones for up to 35 minutes. Set
  `CLUSTER_AGENT_DRAIN_TIMEOUT` (a Go duration such as `90s`) to change the
  wait. When the wait ends, the agent fails the build rows that are still open,
  with an `ERROR:` log line that names the shutdown. The upload endpoint
  answers 503 with `Retry-After` and does not use up the upload token. The
  Deployment's termination grace period must stay above the drain timeout.
- **A restart closes the build rows the previous process left open.** Before,
  a build killed by a restart stayed pending or busy for ever, and its app
  showed "building" with no end. At startup the agent now marks every pending
  or busy build row failed ("interrupted by agent restart"). The agent takes no
  new work until this finishes and the startup pod sweep is done, so the cleanup
  cannot fail a row, or delete a pod, that a new build just made. If the
  database stays unreadable for two minutes, the agent accepts work anyway and
  logs that the rows stay open. This closes the rows that older agents left
  open, the first time the fixed agent starts.

## v1.2.1

Release gate and pipeline fixes, one deploy fix and one one-shot run fix. Everything else behaves as in v1.2.0.

### Fixed
- **A failed upload now ends the deploy job.** When the agent cannot store the
  CLI source archive (for example the registry certificate does not verify), it
  writes a failed build row with one `ERROR:` line under the upload id, so the
  conductor deploy job ends failed with that reason instead of waiting at
  "Wait for build". The CLI now sees the cause after "Failed to store archive"
  instead of the bare phrase. A missing Kubernetes client or build config fails
  the same way.
- **The leak gate catches more.** It now finds RunOS personal access tokens, a
  token hidden by NUL padding, and a tracked file it cannot read. It used to skip
  an unreadable file silently and pass.
- **One-shot run pods are no longer BestEffort.** The Job that `runos apps run`
  creates (database migrations) had no requests or limits, so it was the first
  pod evicted under node disk pressure (exit 143 or 137). `RUN_ONESHOT_JOB`
  takes an optional `resources` block (CPU and memory requests and limits,
  ephemeral-storage request and limit) that the conductor fills from the cluster
  settings. The Job container always gets CPU, memory and ephemeral-storage
  requests. Without the block (an older conductor) the agent sets small
  requests only (100m CPU, 256 MiB memory, 1 GiB ephemeral storage) and no
  limits, so a run that worked before cannot start to fail on a new cap. An
  unknown field in the block is ignored, so an older agent accepts a newer
  conductor's request and keeps today's behaviour.

### Changed
- **The release pipeline is declared for foreman.** It states what the release
  advertises, and records the release on the branch the target names.

## v1.2.1-rc.3

### Fixed
- **One-shot run pods are no longer BestEffort.** The Job that `runos apps run`
  creates (database migrations) had no requests or limits, so it was the first
  pod evicted under node disk pressure (exit 143 or 137). `RUN_ONESHOT_JOB`
  takes an optional `resources` block (CPU and memory requests and limits,
  ephemeral-storage request and limit) that the conductor fills from the cluster
  settings. The Job container always gets CPU, memory and ephemeral-storage
  requests. Without the block (an older conductor) the agent sets small
  requests only (100m CPU, 256 MiB memory, 1 GiB ephemeral storage) and no
  limits, so a run that worked before cannot start to fail on a new cap. An
  unknown field in the block is ignored, so an older agent accepts a newer
  conductor's request and keeps today's behaviour.

## v1.2.1-rc.2

### Fixed
- **A failed upload now ends the deploy job.** When the agent cannot store the
  CLI source archive (for example the registry certificate does not verify), it
  writes a failed build row with one `ERROR:` line under the upload id, so the
  conductor deploy job ends failed with that reason instead of waiting at
  "Wait for build". The CLI now sees the cause after "Failed to store archive"
  instead of the bare phrase. A missing Kubernetes client or build config fails
  the same way.

## v1.2.1-rc.1

Release gate and pipeline fixes only. The agent binary behaves exactly as in v1.2.0.

### Fixed
- **The leak gate catches more.** It now finds RunOS personal access tokens, a
  token hidden by NUL padding, and a tracked file it cannot read. It used to skip
  an unreadable file silently and pass.

### Changed
- **The release pipeline is declared for foreman.** It states what the release
  advertises, and records the release on the branch the target names.

## v1.2.0

### Added
- **Build cache on network storage.** Each build pod's scratch space
  (`/var/lib/buildkit`) can now come from a LINSTOR volume instead of the
  node's disk. Two new `build-settings` ConfigMap keys drive it:
  `buildCacheStorageClass` (empty = the node's disk, the default) and
  `buildCacheSizeGb` (default 50). Conductor sends the resolved StorageClass
  name rather than a mode flag, so there is no way to be in "distributed" mode
  with nothing to ask for; a blank or whitespace-only value falls back to the
  node's disk.

  The distributed shape is a GENERIC EPHEMERAL VOLUME, not a managed PVC:
  Kubernetes creates the claim with the pod and deletes it with the pod, so
  there is no volume pool to lease and no orphan to reclaim. Cache reuse is
  unaffected either way, because layer cache comes from the Harbor registry
  cache import/export, never from this directory.

### Changed
- **The build pod's `emptyDir` is now capped** at `buildCacheSizeGb` (default
  50GB). This is a behaviour change on existing clusters. The volume was
  previously unbounded and carried no `ephemeral-storage` request, so one
  large build could fill a node's root filesystem and take down every workload
  on that node. A build that exceeds the cap now gets its pod evicted, failing
  that one build instead.

### Added (build pipeline, no runtime effect)
- **Leak gate on this public repo.** `scripts/leakcheck.py` blocks internal
  identifiers and credentials from reaching a release. Credential shapes hard-fail
  and can never be baselined; internal identifiers (lab machine names, account
  ids, address literals outside the documentation ranges) ratchet against
  `scripts/leakcheck.baseline`, so an existing finding passes and a new one fails.
  Wired into a pre-commit hook (staged diff), `make leakcheck` (whole tree), a CI
  workflow, and `scripts/release.sh`, where it cannot be skipped.

### Fixed (build pipeline, no runtime effect)
- The release script's own sensitivity floor carried a pre-1.0.1 regex and flagged
  leakcheck's documentation comment, refusing every release in this repo. The floor
  now applies the same value-shape filter as `leakcheck.py`.
- The leak gate's own test fixtures assembled real lab addresses and a real cluster
  id at run time, so the checker could not see them and the file that proves the
  gate works was the one place still leaking. Replaced with stand-ins outside every
  allow-listed range, so the catch assertions still fail if the gate breaks.


## v1.1.6

Finalizes v1.1.6-rc.1 + v1.1.6-rc.2 (dev-verified via cluster pin on tc5-gan).
Ships the read-only cluster AI assistant's in-cluster execution path.

### Added
- **`RUN_READONLY_KUBECTL` instruction** for the conductor cluster assistant.
  Runs an arbitrary kubectl argv inside a dedicated `runos-assistant-reader-exec`
  pod whose ServiceAccount is a read-only identity (`runos-assistant-reader`:
  get/list/watch, no Secrets, no write verbs), so Kubernetes RBAC is the sole
  guardrail and the LLM's argv needs no allow-listing. That pod holds no admin
  token, so a local-file read cannot escalate and a write is API-server denied.
  The agent lazily creates the SA + ClusterRole + kubeconfig ConfigMap + pod on
  first use, execs `["kubectl", ...args]` via the k8s exec API, and idle-reaps
  the shared pod after 15 minutes. Image `alpine/k8s:1.34.1` by default,
  overridable via `ASSISTANT_KUBECTL_IMAGE`.
- **Reader RBAC covers the full platform read surface** the assistant needs
  (previously 403 → the assistant reported resources as absent): CNPG backups
  (`barmancloud.cnpg.io`), GPU (`nvidia.com`), node feature discovery
  (`nfd.k8s-sigs.io`), volume snapshots (`snapshot.storage.k8s.io`), and the
  kubelet-served node subresources `nodes/metrics`, `nodes/stats`, `nodes/proxy`
  (get only). Still get/list/watch only, still no Secrets.

### Fixed
- **Reader RBAC now reconciles instead of sticking at first-write.** The
  ClusterRole rules and kubeconfig ConfigMap reconcile once per agent process,
  independent of whether the reader pod already exists, so a newer agent's rule
  set takes effect on upgrade instead of requiring a manual ClusterRole delete.
  The ClusterRole updates only on actual drift.

## v1.1.6-rc.2

Follow-up candidate to v1.1.6-rc.1 from the assistant's adversarial review:
makes the reader RBAC upgradeable and widens it to the operator groups the
assistant actually needs. Hidden prerelease for targeted dev verification
(cluster pin), not advertised.

### Fixed
- **Reader RBAC now reconciles instead of sticking at first-write.** The
  ClusterRole rules and the kubeconfig ConfigMap were create-if-missing, and the
  ensure ran only when the reader pod was absent, so a newer agent's rule set
  could never take effect on an existing cluster (it needed a manual ClusterRole
  delete). Both now reconcile, once per agent process, independent of pod
  presence, so an upgrade lands the new rules while a prior version's shared pod
  is still running. The ClusterRole updates only on actual drift, so a restart
  with unchanged rules writes nothing.

### Added
- **Reader RBAC covers the remaining platform read surface**, which previously
  returned 403 and made the assistant report resources as absent: CNPG backups
  (`barmancloud.cnpg.io`), GPU (`nvidia.com`), node feature discovery
  (`nfd.k8s-sigs.io`), volume snapshots (`snapshot.storage.k8s.io`), and the
  kubelet-served node subresources `nodes/metrics`, `nodes/stats`, `nodes/proxy`
  (get only; exec/attach need `create`, which stays ungranted). Still
  get/list/watch only, and still no Secrets.

## v1.1.6-rc.1

Candidate for the read-only cluster AI assistant (Phase 2). Hidden prerelease for
targeted dev verification (cluster pin), not advertised.

### Added
- **`RUN_READONLY_KUBECTL` instruction.** Runs an arbitrary kubectl argv on
  behalf of the conductor's cluster assistant and returns stdout/stderr/exit
  code. The argv is deliberately NOT allow-listed: it executes inside a
  dedicated `runos-assistant-reader-exec` pod whose ServiceAccount is a
  read-only identity (`runos-assistant-reader`: get/list/watch, no Secrets, no
  write verbs), so Kubernetes RBAC is the sole guardrail. That pod holds no
  admin token, so a local-file read cannot escalate and a write is denied by the
  API server. The cluster agent lazily creates the SA + ClusterRole + kubeconfig
  ConfigMap + pod on first use, execs `["kubectl", ...args]` into it via the k8s
  exec API, and idle-reaps the shared pod after 15 minutes. The kubectl image is
  `alpine/k8s:1.34.1` by default, overridable via `ASSISTANT_KUBECTL_IMAGE`.

## v1.1.5

Finalizes v1.1.5-rc.1 (VCS/CI deploy env-file resolution, dev-verified via
cluster pin) and raises the exec-sql read cap.

### Fixed
- **VCS/CI deploys resolve committed `env:` / `secretEnv:` file paths against
  the manifest's own directory, not the repo clone-root** (from v1.1.5-rc.1).
  Paths are anchored at the config yaml's directory, traversal outside the
  clone is rejected, and a committed-but-missing `env:` file fails the fetch
  loudly instead of shipping empty env (which silently dropped keys like a
  source-IP allowlist). A gitignored `secretEnv:` file absent on the checkout
  stays tolerated (secrets come from server state).

### Changed
- **VCS source-fetch carries the resolved env contract the conductor consumes**
  (from v1.1.5-rc.1): `resolvedEnvVars` / `resolvedSecretEnvVars` with explicit
  three-state present/absent semantics, dotenv-parsed in lockstep with the CLI
  parser.
- **exec-sql SELECT row cap raised from 10 to 100** (postgres and mysql). 10
  rows made read-only introspection awkward; 100 matches the ClickHouse
  exec-sql cap. Truncation behavior and the `truncated` flag are unchanged.

## v1.1.5-rc.1

Candidate for VCS/CI deploy env-file resolution. Hidden prerelease for targeted
dev verification (cluster pin), not advertised.

### Fixed
- **VCS/CI deploys resolve committed `env:` / `secretEnv:` file paths against
  the manifest's own directory, not the repo clone-root.** A monorepo app whose
  config yaml lives in a subdirectory had its referenced env files looked up at
  the clone-root, found nothing, and deployed with EMPTY env. Security teeth: an
  empty env drops keys like the source-IP allowlist (`ALLOWED_CIDRS`), silently
  disabling an in-app control with no error. Paths are now anchored at the config
  yaml's directory, traversal outside the clone is rejected, and a
  committed-but-missing `env:` file fails the fetch loudly instead of shipping
  empty. A gitignored `secretEnv:` file that is absent on the checkout is
  expected and tolerated (secrets come from server state).

### Changed
- **VCS source-fetch now carries the resolved env contract the conductor
  consumes**, mirroring a CLI deploy. The response ships `resolvedEnvVars` /
  `resolvedSecretEnvVars` with explicit three-state present/absent semantics:
  field omitted (no `env:`/`secretEnv:` key) -> conductor preserves live
  ConfigMap/Secret; field present, including empty `{}` -> conductor applies
  (full replace, an empty committed file legitimately clears it). The cluster
  agent holds the checkout and dotenv-parses the files (the conductor has no
  parser), with the parser kept byte-for-byte in lockstep with the CLI's so a
  committed `.config.env` is interpreted identically on both deploy paths.

## v1.1.4

### Fixed
- **A panic in any instruction handler can no longer crash the agent pod.** The
  inbound-instruction dispatch (`go handleInstruction`) had no recover boundary
  anywhere in the binary, so a single handler panic (a control-plane payload
  parse, a client-go / SQL / serialization edge, or any future handler) would
  unwind the goroutine and CrashLoopBackOff the whole per-cluster control surface
  (uploads, webhooks, builds, SQL, Harbor). Dispatch now goes through
  `safeHandleInstruction`, which recovers, logs the value + stack, replies with an
  error for the instruction's tag (so the caller is not left hanging), and lets
  the stream keep serving. Mirrors the node agent's existing guard.

## v1.1.3

Security hardening (audit follow-ups), with regression tests.

### Security
- **SSRF guard on the web-request handlers.** `WEB_REQUEST` and
  `WEB_REQUEST_FOLLOW` now refuse to connect to loopback, link-local, or cloud
  instance-metadata (`169.254.169.254`) addresses, and pin the dial to the
  validated IP so DNS cannot rebind to a blocked address between the check and
  the connection. The check lives in the dialer, so it also covers every redirect
  hop (a vetted URL that 3xx-redirects to the metadata IP is blocked). In-cluster
  private (RFC1918) targets stay allowed and `allowInsecure` still controls TLS
  verification only. Mirrors the node agent's guard. Closes the path by which a
  single inbound instruction could exfiltrate cloud IAM credentials.
- **Read-only SQL connections hard-block writes.** With `readWrite=false`, a
  non-read statement (including comment-/whitespace-prefixed writes, `SET`, and
  DDL) is refused before execution rather than routed to the write path. This is
  the authoritative gate for MySQL (whose `SET SESSION READ ONLY` does not block
  autocommit DML) and defense-in-depth for Postgres.

### Fixed
- **`PullArchive` size cap.** Streaming a CLI-archive layer out of Harbor is now
  bounded to the layer's advertised size (a descriptor that streams more than it
  claims is rejected) and to a 1 GiB hard ceiling, so a compromised or corrupt
  registry layer cannot fill disk/memory unbounded.

## v1.1.2

Reliability + robustness pass (from an audit), plus regression tests pinning the
agent's defensive logic.

### Fixed
- **Bootstrap no longer crashes the pod on a transient error during cluster
  creation.** The startup chain (k8s client, runos-config ConfigMap, TLS secret,
  credential generation, initial connect) was a series of `log.Fatalf`, so any
  transient hiccup at the most fragile moment (API server warming up, a secret not
  yet propagated by the installer, Nodeward briefly unreachable, DNS not ready)
  turned into CrashLoopBackOff with a raw Go fatal. It now retries transients with
  per-step timeouts and throttled log lines; only a malformed cert already at rest
  is fatal (with a `kubectl delete secret` remediation hint).
- **Reconnect is now indefinite** with capped exponential backoff (was a hard exit
  after 10 attempts, which required a pod restart for any control-plane outage
  longer than ~10 minutes). Disconnection is surfaced via the health endpoint
  instead of exiting.
- **The upload + liveness webhook servers can no longer kill the agent** — they log
  and retry their bind on failure instead of `log.Fatalf`, so the :8081 upload
  server can't sever the gRPC control link.
- **`WEB_REQUEST_FOLLOW`** no longer panics on a malformed redirect/login URL
  (unchecked `http.NewRequest` error) and returns the real final HTTP status (was
  hardcoded `"200 OK"`).
- **Context-bounded** the git clone/fetch shell-outs and several previously
  unbounded k8s/SQL calls (secret writes, pod listing with a server-side cap, job
  delete, schema introspection) so a hung remote/API can't wedge a handler.

### Tests
- Pin the retryable-vs-fatal bootstrap classification + the backoff schedule, the
  web-request nil-guard + real-status, the SQL read/write classification incl. the
  comment/whitespace/SET/CTE bypass cases, the VCS path-traversal guard (incl.
  sibling-prefix escape), and BuildKit credential redaction.

## v1.1.1

- Fix: datastore tables are now correctly prefixed `cluster_agent_` in the shared
  `runos` database. The GORM models' explicit `TableName()` returned unprefixed
  names, which overrides the `NamingStrategy` table prefix, so migrations created
  bare tables (e.g. `buildkit_jobs`). `TableName()` now returns the full prefixed
  name (`cluster_agent_buildkit_jobs`, ...), with a regression test over the
  migrated schema. No data migration: the agent re-provisions the prefixed tables
  on the system Postgres; any bare tables from v1.1.0 are orphaned and can be
  dropped.

## v1.1.0

Datastore moves to the cluster's system PostgreSQL; the agent is now stateless.

- Build jobs, logs, one-shot job records, the SQL schema cache, and single-use
  upload/pull tokens now persist in the RunOS control plane's system PostgreSQL
  instead of a local SQLite file. The agent discovers that database via a
  control-plane-maintained `runos-system-db` ConfigMap, self-provisions a `runos`
  database and role (storing the generated password in a Secret), and migrates
  its `cluster_agent_`-prefixed schema automatically.
- Self-healing connection: the datastore is reconciled in the background, so the
  agent never crashes if PostgreSQL is briefly unavailable, retries indefinitely,
  and reconnects and re-provisions automatically if the system database is moved
  to a different instance.
- Upload/pull tokens are now hashed at rest (SHA-256); the raw token is never
  stored.
- The agent is stateless: the `/data` PersistentVolume is gone.
- The binary is now built CGO-free with pure-Go drivers, so the multiarch image
  cross-compiles natively (no QEMU) and release builds are substantially faster.

## v1.0.0

First public release of the RunOS cluster agent.

- Source-available under the Elastic License 2.0.
- Published as a multiarch (`linux/amd64` + `linux/arm64`) container image to
  `ghcr.io/runos-official/clusteragent`, built by GitHub Actions on a `v*` tag
  with a keyless Sigstore build-provenance attestation. The rendered Kubernetes
  deploy manifest and a `checksums.txt` ship as release assets.
- Pre-release tags (`-rc.N`) publish a hidden release candidate: pushed and
  pinnable by exact version, never tagged `:latest`, and excluded from the
  "Latest release" pointer, so normal consumers keep getting the latest stable.
- Verify a release image with:
  `gh attestation verify oci://ghcr.io/runos-official/clusteragent:1.0.0 --repo runos-official/clusteragent`.

## v0.17.0

Baseline of the public release pipeline.

- Build and version are now driven by the git tag: `version.Version` is injected
  at build time via `-ldflags`, and the multiarch image is published to
  `ghcr.io/runos-official/clusteragent` by GitHub Actions on a `v*` tag push.
- Releases carry a keyless Sigstore build-provenance attestation bound to the
  image digest, plus the rendered deploy manifest and its checksum.
- Pre-release tags (`-rc.N`) publish a hidden release candidate: the image is
  pushed and pinnable by exact version, but is never tagged `:latest` and is
  flagged a GitHub prerelease, so normal consumers keep getting the latest
  stable while testers opt in by pinning the exact version.