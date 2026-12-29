# MeshKit Architecture

MeshKit is primarily a shared Go library for the Meshery ecosystem, not a single
application. Most top-level directories are reusable packages; the executable entrypoints
live under `cmd/`, notably `cmd/errorutil` and `cmd/syncmodutil`.

Go toolchain: `go.mod` pins `go 1.26.4`; CI builds with Go 1.26 (see
`.github/workflows/ci.yml`, which also uses `go-version-file: go.mod`).

## Core pipeline 1: structured errors

The structured error pipeline spans several packages:

- `errors/` defines the shared MeshKit error types (`Error`, `ErrorV2`) and the
  `New(...)` / `NewV2(...)` / `NewV3(...)` constructors used across the entire Meshery code base
  (`NewV3` adds nested causes and remediations, see [errors.md](errors.md)).
- Package-local `error.go` files define concrete errors for each package/component.
- `logger/` enriches log output with MeshKit error metadata such as code, severity,
  cause, and remediation.
- `cmd/errorutil` scans the repository, analyzes those definitions, updates placeholder
  codes using `helpers/component_info.json`, and writes export/analysis artifacts under
  `helpers/`. The `error-codes-updater` GitHub workflow runs it on CI and publishes the
  export into `meshery/meshery`'s docs data, which is how the error-code reference at
  docs.meshery.io/reference/error-codes stays generated from this repo.

Full conventions and workflow: [errors.md](errors.md).

## Core pipeline 2: MeshModel registration

- `models/registration/` ingests model packages from directories, YAML/JSON files,
  nested archives (zip/tar), and OCI artifacts, then assembles a `PackagingUnit`
  (one model definition plus its components, relationships, and connections).
- `models/meshmodel/registry/` persists registrants, models, components, and
  relationships through GORM-backed registry helpers (`RegistryManager`).
- Schema definitions themselves come from `github.com/meshery/schemas`; in this repo,
  focus on how MeshKit loads, normalizes, registers, and persists those entities rather
  than treating MeshKit as the schema source of truth.

Pipeline rules and caveats: [registration.md](registration.md).

## Cross-cutting packages

Intentionally reusable across Meshery services and tools:

- `database/` wraps GORM setup for SQLite and Postgres.
- `tracing/` provides OpenTelemetry initialization plus HTTP middleware and client
  transport helpers (see `tracing/README.md`).
- `logger/`, `utils/`, `encoding/`, and `converter/` provide shared support code used by
  Meshery services and tools.
- Within a process, [`kompose.Convert`](../../utils/kubernetes/kompose/convert.go)
  serializes calls through working-file cleanup and restoration of the shared Logrus
  exit handler. It creates `~/.meshery`, readable only by its owner, when the folder is
  missing, and keeps its working files there while it runs. Input left by an interrupted
  conversion is overwritten. Kompose resolves relative paths from that folder.
- YAML is written with `go.yaml.in/yaml/v3`, the maintained continuation of the archived
  `gopkg.in/yaml.v3`, whose emitter drops the line breaks at the start of a string. Writers
  that encode Go values (`encoding.Marshal`'s YAML fallback, `utils.WriteYamlToFile`, the
  Kubernetes manifest converter, the Helm manifest writer, the compose version rewrite and
  the GitHub generator) go through `internal/yamlwrite`, which falls back to
  `gopkg.in/yaml.v3` only for a value that holds or returns (through `MarshalYAML`) a
  `gopkg.in/yaml.v3` `Node`; the maintained library would write such a node's fields
  instead of its value. `encoding.Unmarshal` still reads with `gopkg.in/yaml.v3`, because
  callers' `UnmarshalYAML(*yaml.Node)` methods take that library's `Node`. Call
  `yamlwrite.Marshal`, `Encode` or `NewEncoder` rather than `yaml.Marshal` for new writers,
  and pass indent 2, as every writer does. At any other indent, including the 4 that
  `yaml.Marshal` uses, both emitters give a literal block inside a sequence item an
  indentation indicator its lines do not follow, so a list item that spans lines and starts
  with a space or a line break (a container's `command`, a CRD's
  `x-kubernetes-validations` rule) reads back wrong or not at all.
- The yaml.v3 emitters write a string that spans lines as a literal block (`|`), and when
  the string starts with a tab that block cannot be read back: `gopkg.in/yaml.v2` and both
  yaml.v3 modules reject it with "found a tab character where an indentation space is
  expected" (yaml/go-yaml#383; `go.yaml.in/yaml/v4` has the same emitter code).
  `yamlwrite.QuoteTabLedBlock` sets such a node to double-quoted style. `encoding.ToYaml`
  calls it on the node tree it builds. A Go value cannot choose a string's style, so
  `internal/yamlwrite` reads a written document that contains a tab back as a node tree,
  standing in for its tabs with a character the text lacks, quotes those strings and writes
  the tree again; any other document is returned byte for byte. Strings whose tabs come
  after the first character keep their literal block. `sigs.k8s.io/yaml` and
  `gopkg.in/yaml.v2` already write such strings double-quoted.
- `utils/kubernetes/` builds Kubernetes and Helm clients from a kubeconfig through a
  `RESTClientGetter` that keeps exec credential plugins working (client-go runs them),
  and provides canonical cluster identity resolution (`GetClusterID` and cached
  `(*Client).ClusterID` via the `kube-system` namespace UID).
  When replacing an existing core-group Pod or PersistentVolumeClaim, `ApplyManifest` carries
  forward the live node or volume binding if the manifest omits it. The live
  resource version ties the replacement to the same read. Kubernetes validates
  any explicitly supplied binding. When carrying a volume binding forward, or
  when the manifest names the same volume as the live claim, `ApplyManifest` also
  retains the volume controller's binding annotations that the manifest omits.
  The same replacement keeps fields the API server filled in on create, such
  as the default service account and token volume. For a claim's storage class,
  and a Pod's token volume, pull secrets and priority class name, MeshKit carries
  the live value forward when the manifest omits it, managed fields record the
  object's spec and no manager owns the field (for the token volume, that volume).
  A storage class counts as explicit only
  when the managed fields entry that owns it also owns `accessModes`, meaning it
  was set at create; otherwise, as with a retroactively assigned class, it is
  carried too.
  Kubernetes validates the replacement if the field was managed explicitly or
  the object lacks that field history. The default
  `not-ready`/`unreachable` tolerations are not copied, because DefaultTolerationSeconds
  adds them again on update. Fields from third-party webhooks, RuntimeClass scheduling
  and `matchLabelKeys` affinity are outside this handling.
  Known cloud plugins (`aws eks get-token`, `aws-iam-authenticator`,
  `gke-gcloud-auth-plugin --use_application_default_credentials`) are instead replaced
  by in-process token minting in `utils/kubernetes/cloudauth`, the only package that
  imports the AWS and Google SDKs. Interception is fenced on purpose, because a token
  carries the Meshery process's own cloud identity and kubeconfigs often come from
  someone else: it is skipped when the config already has a token, basic auth, or a
  client certificate (client-go precedence), when the stanza selects its own identity
  (static AWS keys in exec env, the gcloud CLI account, impersonation), and when the
  server fails the cloud endpoint checks. The Authenticator and
  `cloudauth.MintEKSToken` share EKS host and signing region checks.
  Both clouds require HTTPS, verified TLS and no `proxy-url`.
  GKE accepts `*.gke.goog` or Connect Gateway. A GKE IP
  endpoint is accepted only when `container.clusters.get` or
  `container.clusters.list` shows that same IP and the kubeconfig CA (PEM) on
  a cluster in a trusted project. Trusted projects are only the ADC project
  and the process's `GOOGLE_CLOUD_PROJECT` / `GOOGLE_PROJECT`; the kubeconfig
  cannot add one. The `gke_<project>_<location>_<cluster>` context or cluster
  name is only a hint for the get call, used when its project is trusted and
  never queried otherwise; the four most recent distinct names seen for the
  same IP and CA are kept and each trusted one is tried with a get call,
  newest first, so a later kubeconfig's name is used from the next lookup
  even after an earlier wrong one. A list
  with `missingZones` and no match is a failed lookup. A refused endpoint is
  not looked up again for about five minutes per IP and CA, with or without
  the plugin on PATH, so an IAM, project or hint fix takes effect after that
  window or a process restart. There is no static GKE IP list:
  Google's published cloud ranges cover every customer prefix, they change
  often, and private control planes use customer addresses. The endpoint is
  refused without calling the Container API when the kubeconfig CA cannot be
  read or parsed as PEM or no project is trusted; the lookup stops and
  refuses when a request cannot be made, the API is unreachable or times
  out, a response body cannot be read, or a 200 response is not valid JSON;
  otherwise it refuses when no get or list call (whatever 401, 403 or 5xx
  answers the others gave) returns a cluster matching the IP and CA. A
  refused endpoint uses the exec plugin when it is on PATH and returns
  `ErrUntrustedClusterEndpoint` otherwise. A confirmed IP endpoint logs
  `ErrInProcessGKEIPMinting` once per setup. The first token is minted when
  the kubeconfig is loaded or the client is built, then reused until near
  expiry or a 401; it is cached per cluster identity, and per verified
  endpoint for GKE IP. `MESHKIT_DISABLE_INPROCESS_CLOUD_AUTH=true` disables
  minting for the process. The same name on a kubeconfig user's exec env
  disables it for every context that uses that user
  (`SetInProcessCloudAuthForContext` writes it on the context's AuthInfo, so
  contexts sharing a user switch together). No lock is held across
  network I/O; setups and mints are single-flight and deadline-bounded. The
  package doc covers the credential chains, the endpoint rules, the API
  lookup, the fallback to the plugin binary, and both disable switches.
- `broker/` provides messaging abstractions with NATS and in-process channel backends;
  the event-streaming primitives shared with Meshery Server are documented in
  [../event-streaming.md](../event-streaming.md). Durable JetStream delivery is an
  optional capability (`broker.DurablePublisher`, `broker.DurableSubscriber`),
  implemented only by the NATS handler and found by type assertion. See [../../broker/README.md](../../broker/README.md).
  `broker/nats` tests start an embedded nats-server (`runServer`), so they need no
  external broker.
- `generators/` builds MeshModel models/components from upstream sources (Artifact Hub,
  GitHub); `registry/` holds spreadsheet-driven registry tooling; `files/` handles file
  identification, sanitization, and conversion; `utils/walker/` crawls remote repositories
  for import and is documented in [../git-walkers.md](../git-walkers.md); `config/`, `schema/`, `schemas/`,
  `validator/`, `orchestration/`, and `encoding/` round out the shared surface. `schema/cel`
  evaluates a CRD-derived component schema's CEL rules (`x-kubernetes-validations`) against a
  configuration; its package doc covers the behavior.
- `generators/github` downloads and unpacks each source into a directory of its own
  (`os.MkdirTemp`) and removes it before `GetPackage` returns; the package keeps its
  manifest in memory for `GenerateComponents`. Never work directly in the shared
  `os.TempDir()` root: Helm loads a chart from the directory that holds a file, so
  anything already there (a stray `Chart.yaml`, other programs' symlinks) would be read
  as part of the package (meshery/meshery#10504). `generators/github/temp_dir_test.go`
  checks that generation leaves the temp root as it found it.
- The http/https URL source of `generators/github`, and the Artifact Hub generator's
  repository index (`RepoUrl`) and chart (`ChartUrl`) fetches, download with
  `utils.DownloadFilePublicOnly` or `utils.ReadRemoteFilePublicOnly`. By default they reach
  public addresses only, checked before each request, at connect time and on every redirect.
  `MESHKIT_ALLOWED_INTERNAL_HOSTS` (comma-separated hostnames, IPs or CIDRs) opts internal
  hosts in, but cloud metadata addresses, and the NAT64 and 6to4 addresses that lead to
  them, stay blocked even when listed explicitly.
  `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` are honored; behind a proxy the destination is
  checked by resolving it before the request, and the proxy does the final resolution.
  The destination host must therefore also resolve locally: without that the download fails,
  even for an allowlisted host.
  `MESHKIT_DOWNLOAD_TIMEOUT` overrides the 5-minute timeout. `MESHKIT_DOWNLOAD_MAX_BYTES`
  (a positive number of bytes) or `utils.PublicDownloadOptions.MaxBytes` overrides the
  default 100 MiB response size limit. An oversized response returns an error, and a
  partial downloaded file is removed. Guarded Helm chart downloads use a private temporary
  directory and never reuse a file from the shared temporary directory. The rules are documented on the
  functions in [`safe_download.go`](../../utils/safe_download.go).
- In an archive, `generators/github` converts the files at the top level, each Helm chart once
  as a directory, and the YAML and JSON files in folders. Of a file in a folder, and of a chart
  in a folder below the top level, only the CRDs and OpenAPI documents are kept. A top-level
  file or chart that cannot be converted fails the archive, and nothing of it is written;
  anything deeper is reported and skipped, but the CRDs and OpenAPI documents that can still be
  read from it are kept. An archive that gives no output at all is an error: the first skipped
  one, or else `ErrNoComponentsInArchive`, which `GetPackage` returns unwrapped
  so that its code is kept.
  See `convertArchive` in [`url.go`](../../generators/github/url.go);
  `generators/github/archive_folders_test.go` covers the cases.

## Helm chart export

[`converter/helm.go`](../../converter/helm.go) escapes every `{{` in the generated
Kubernetes manifest so Helm reproduces the original text when it renders the chart.
This preserves expressions embedded in Kubernetes configuration, such as Prometheus
alert messages. It also leaves intentional Helm expressions such as `{{ .Values.x }}`
as literal text. The exported chart supplies no values for those expressions.

The converter writes a single `templates/manifest.yaml` when the escaped manifest
fits within Helm's per-file limit. Larger manifests are split between YAML documents
into numbered template files. Measuring after escaping accounts for the extra bytes
in the templates Helm reads.

[`converter/tests/helm_render_test.go`](../../converter/tests/helm_render_test.go) renders
the packaged chart and checks the resulting manifest, including when escaping makes
a multi-resource design large enough to split.

## Executable entrypoints (`cmd/`)

- `cmd/errorutil` - the error-code utility described above.
- `cmd/syncmodutil` - synchronizes a destination `go.mod` with a source `go.mod`
  (rewrites shared `require` versions and appends a pinning `replace` block) so Go
  plugin builds link against identical dependency versions. See `cmd/syncmodutil/README.md`
  for behavior, the `--err` flag, and caveats.
