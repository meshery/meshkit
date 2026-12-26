# Offline Kubernetes API Lifecycle Check

`kubernetes.CheckDeprecatedAPIs` checks rendered YAML or JSON Kubernetes manifests for deprecated and removed API versions against an explicit target Kubernetes release. It runs offline with no cluster connection, no network requests, and no mutation of the input bytes.

## Usage

```go
report, err := kubernetes.CheckDeprecatedAPIs(manifestBytes, "1.22")
if err != nil {
    return err
}

for _, f := range report.Findings {
    fmt.Printf("doc=%d %s %s/%s: %s\n", f.DocumentIndex, f.APIVersion, f.Namespace, f.Name, f.Status)
}
```

### Target version format

`targetVersion` accepts explicit Kubernetes releases in `major.minor` or `major.minor.patch` form with an optional leading `v` (for example `"1.21"`, `"v1.21"`, `"1.22.0"`, or `"v1.22.3"`). Values are normalized to `major.minor` in `APILifecycleReport.TargetVersion`.

Empty strings, malformed values, prerelease/build suffixes (such as `"1.22.0-rc.1"`), major versions other than `1`, and versions outside the catalogue's supported range (`minVersion`..`maxVersion`, currently `1.16`..`1.34`) return `ErrInvalidTargetKubeVersion`.

### Document parsing

Manifests are split with the existing `splitManifests` helper and filtered with `isEmptyDocument`, then decoded with `GetObjectFromManifest`.

- Multi-document YAML streams handle plain `---`, `--- # comment`, trailing spaces, CRLF line endings, and inline `--- {...}` documents.
- Single JSON objects are decoded through the same serializer.
- Empty and comment-only documents are skipped.
- Kubernetes `List` documents (such as `v1 List` and built-in `*List` item collections recognized by the checker's private built-in scheme) expand `items` and classify each contained resource while preserving the containing `DocumentIndex` and each item's identity.
- Discovery objects such as `v1 APIResourceList` and `v1 APIGroupList` are assessed as single objects. Their registered types contain `resources` or `groups`, not an `Items` collection, so they are not expanded as resource lists.
- For recognized typed lists (for example, `v1 PodList`), items omitting both `apiVersion` and `kind` inherit the wrapper's API version and the kind without the `List` suffix. Explicit item types are preserved. Generic `v1 List` items and partially specified item types must supply both fields.
- Recognized list wrappers require array-valued `items`; omitted or null `items` represent an empty list. Other values return `ErrDecodeManifestLifecycle`. Unrecognized list GVKs, including core `v2 List`, remain single `unchecked` findings.
- `APILifecycleFinding.DocumentIndex` is the 1-based index of non-empty documents (matching `ApplyManifest`).
- Decode failures and documents missing `apiVersion` or `kind` return `ErrDecodeManifestLifecycle` naming the 1-based document index. A YAML document-end marker (`...`) may terminate a document, followed by comments or a new document introduced with `---`. Content after `...` without a new document-start marker is rejected rather than silently skipped; no partial report is returned.

## Status Semantics

Resources are classified strictly by full `GroupVersionKind` (never by `Kind` alone):

1. If the GVK is present in `utils/kubernetes/api_lifecycle_catalog.json`:
   - `removed` when `removedIn` is set and `targetVersion >= removedIn`
   - `deprecated` when `deprecatedIn` is set and `targetVersion >= deprecatedIn`
   - `current` otherwise
2. Otherwise, if the checker's private built-in scheme recognizes the GVK:
   - `current`
3. Otherwise:
   - `unchecked`

> **Note:** The fallback recognition check uses a private scheme initialized with client-go's built-in registrations and reflects the `k8s.io/api` version pinned in `go.mod` (`v0.34.3`). It covers built-in core Kubernetes API groups compiled into `k8s.io/client-go/kubernetes/scheme`, does not assert which Kubernetes release introduced an API version (for example, `networking.k8s.io/v1 Ingress`, introduced in `1.19`, reports `current` at target `1.18`), and does not include CRDs, custom API groups, or out-of-tree extension/aggregator schemes (those are reported as `unchecked`).

An API kind existing in another version does not make an unknown GVK recognized. For example, `apps/v1beta1 ReplicaSet` is `unchecked`; the legacy ReplicaSet APIs are `extensions/v1beta1` and `apps/v1beta2`.

Registrations made by the consuming application in the global `scheme.Scheme` do not affect classification or list expansion.

When `status` is `deprecated` or `removed`, findings include `deprecatedIn` / `removedIn`, `replacement` (when a direct replacement GVK exists), `guidance`, and `sourceRef`. Current and unchecked findings omit those fields.

## Catalogue Schema

The checked-in catalogue lives at [api_lifecycle_catalog.json](../utils/kubernetes/api_lifecycle_catalog.json) and is embedded into the package via `//go:embed`.

The catalogue includes APIs deprecated within the supported range even when their recorded removal is later than `maxVersion`. Consult the [catalogue entries](../utils/kubernetes/api_lifecycle_catalog.json) for lifecycle dates, replacements, guidance, and upstream metadata references in `sourceRef`.

The catalogue also covers deprecations recorded only in upstream `types.go` comments:

| API version | Kinds | Deprecated | Removed |
| --- | --- | --- | --- |
| `rbac.authorization.k8s.io/v1alpha1` | `Role`, `RoleBinding`, `ClusterRole`, `ClusterRoleBinding` | 1.17 | 1.23 |
| `scheduling.k8s.io/v1alpha1` | `PriorityClass` | Undated upstream | 1.23 |
| Core `v1` | `ComponentStatus` | 1.19 | No announced removal |

The [Kubernetes 1.23 changelog](https://github.com/kubernetes/kubernetes/blob/v1.23.0/CHANGELOG/CHANGELOG-1.23.md) records the alpha RBAC and PriorityClass removals. The alpha RBAC comments project removal in 1.22; the actual removal in 1.23 takes precedence. PriorityClass has no dated deprecation notice in the pinned comments, so its entry records only removal: before 1.23 it reports `current` under the catalogue's date-based semantics, without certifying that it was not deprecated. ComponentStatus has no direct replacement GVK; check individual control-plane health endpoints instead.

An omitted replacement does not assert that no newer API exists; consult the entry's guidance for metadata limitations. Generated future lifecycle dates describe this snapshot and do not independently verify future server behavior. The catalogue's `maxVersion` remains the target-version limit.

Top-level fields:

| Field | Description |
| --- | --- |
| `catalogVersion` | Version identifier for the catalogue snapshot (for example `k8s-1.16-to-1.34`). |
| `minVersion` | Lowest supported Kubernetes `major.minor` release. |
| `maxVersion` | Highest supported Kubernetes `major.minor` release. |
| `sourceUrl` | Canonical upstream reference URL. |
| `entries` | Array of GVK lifecycle records. |

Each entry supports:

| Field | Required | Description |
| --- | --- | --- |
| `group` | No | API group (`""` for core `v1`). |
| `version` | Yes | API version (for example `v1beta1`). |
| `kind` | Yes | Resource kind (for example `Ingress`). |
| `deprecatedIn` | Conditional | `1.<minor>` release where the GVK was deprecated. At least one of `deprecatedIn` or `removedIn` is required. May be newer than `maxVersion` when upstream has already announced a future deprecation. |
| `removedIn` | Conditional | `1.<minor>` release where the GVK stopped being served. Must be `>= deprecatedIn` when both are set. May be newer than `maxVersion` when upstream has already announced a future removal. |
| `replacement` | No | Replacement `APIGVK` (`group`, `version`, `kind`). Omitted when there is no direct API replacement or the pinned upstream metadata does not declare one; consult `guidance`. |
| `guidance` | No | Short migration note summarizing notable schema or behavior changes. |
| `sourceRef` | Yes | Direct reference URL (typically an anchor in the Kubernetes Deprecated API Migration Guide). |

## Structured Errors

Numeric code allocations are defined in [error.go](../utils/kubernetes/error.go).

| Code Symbol | When Returned |
| --- | --- |
| `ErrInvalidTargetKubeVersionCode` | Invalid, malformed, prerelease, or out-of-range `targetVersion`. |
| `ErrDecodeManifestLifecycleCode` | A non-empty document cannot be decoded as a Kubernetes object (includes 1-based document index). |
| `ErrAPILifecycleCatalogCode` | Defensive error if the embedded catalogue fails JSON decoding or integrity checks. |

## Updating for a New Kubernetes Release

1. Review the upstream [Kubernetes Deprecated API Migration Guide](https://kubernetes.io/docs/reference/using-api/deprecation-guide/) and the release announcement for newly deprecated or removed GVKs.
2. Cross-check `deprecatedIn`, `removedIn`, and `replacement` against the upstream `zz_generated.prerelease-lifecycle.go` **and also check `types.go` comments**, including types recognized by the built-in scheme but absent from the catalogue. Some deprecations exist only in comments. When projected removal dates conflict with actual server behavior, verify release changelogs and API server storage registration for the relevant tags; cite the source establishing the actual removal. Do not infer a deprecation date from an undated notice.
3. Update `utils/kubernetes/api_lifecycle_catalog.json`:
   - Advance `maxVersion` and `catalogVersion`.
   - Add new entries or update existing entries with verified `sourceRef` URLs.
4. Add behavioral tests at the release before and at each known deprecation/removal boundary, including entries without a removal date. Avoid a test that scans upstream comment text for catalogue completeness.
5. Run `go test ./utils/kubernetes -run TestAPILifecycleCatalogIntegrity -race -count=1` and the full test suite (`make test`).
6. Update any `targetVersion` upper-bound assertions in `utils/kubernetes/api_lifecycle_test.go` and this doc.
