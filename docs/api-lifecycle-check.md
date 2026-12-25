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
- Kubernetes `List` documents (such as `v1 List` and built-in `*List` resources recognized by the checker's private built-in scheme) expand `items` and classify each contained resource while preserving the containing `DocumentIndex` and each item's identity.
- For recognized typed lists (for example, `v1 PodList`), items omitting both `apiVersion` and `kind` inherit the wrapper's API version and the kind without the `List` suffix. Explicit item types are preserved. Generic `v1 List` items and partially specified item types must supply both fields.
- Recognized list wrappers require array-valued `items`; omitted or null `items` represent an empty list. Other values return `ErrDecodeManifestLifecycle`. Unrecognized list GVKs, including core `v2 List`, remain single `unchecked` findings.
- `APILifecycleFinding.DocumentIndex` is the 1-based index of non-empty documents (matching `ApplyManifest`).
- Decode failures and documents missing `apiVersion` or `kind` return `ErrDecodeManifestLifecycle` naming the 1-based document index.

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

Registrations made by the consuming application in the global `scheme.Scheme` do not affect classification or list expansion.

When `status` is `deprecated` or `removed`, findings include `deprecatedIn` / `removedIn`, `replacement` (when a direct replacement GVK exists), `guidance`, and `sourceRef`. Current and unchecked findings omit those fields.

## Catalogue Schema

The checked-in catalogue lives at [api_lifecycle_catalog.json](../utils/kubernetes/api_lifecycle_catalog.json) and is embedded into the package via `//go:embed`.

The catalogue includes APIs deprecated within the supported range even when their recorded removal is later than `maxVersion`. The following entries follow the pinned `k8s.io/api v0.34.3` generated lifecycle metadata:

| API | Deprecated | Recorded removal | Declared replacement |
| --- | --- | --- | --- |
| `storage.k8s.io/v1beta1 VolumeAttributesClass` | 1.34 | 1.37 | `storage.k8s.io/v1 VolumeAttributesClass` |
| `storage.k8s.io/v1alpha1 VolumeAttributesClass` | 1.32 | 1.35 | `storage.k8s.io/v1 VolumeAttributesClass` |
| `networking.k8s.io/v1beta1 IPAddress` | 1.34 | 1.37 | Not declared in pinned metadata |
| `networking.k8s.io/v1beta1 ServiceCIDR` | 1.34 | 1.37 | Not declared in pinned metadata |
| `certificates.k8s.io/v1alpha1 ClusterTrustBundle` | 1.34 | 1.37 | Not declared in pinned metadata |
| `storagemigration.k8s.io/v1alpha1 StorageVersionMigration` | 1.33 | 1.36 | Not declared in pinned metadata |

Each entry links to its upstream metadata in `sourceRef`. A missing replacement means the pinned metadata does not declare one; it does not assert that no newer API exists. Generated future lifecycle dates describe this snapshot and do not independently verify future server behavior. Targets beyond 1.34 remain unsupported.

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
| `replacement` | No | Replacement `APIGVK` (`group`, `version`, `kind`). Omitted when there is no direct API replacement (such as `policy/v1beta1 PodSecurityPolicy`). |
| `guidance` | No | Short migration note summarizing notable schema or behavior changes. |
| `sourceRef` | Yes | Direct reference URL (typically an anchor in the Kubernetes Deprecated API Migration Guide). |

## Structured Errors

| Code Symbol | Code | When Returned |
| --- | --- | --- |
| `ErrInvalidTargetKubeVersionCode` | `meshkit-11377` | Invalid, malformed, prerelease, or out-of-range `targetVersion`. |
| `ErrDecodeManifestLifecycleCode` | `meshkit-11378` | A non-empty document cannot be decoded as a Kubernetes object (includes 1-based document index). |
| `ErrAPILifecycleCatalogCode` | `meshkit-11379` | Defensive error if the embedded catalogue fails JSON decoding or integrity checks. |

## Updating for a New Kubernetes Release

1. Review the upstream [Kubernetes Deprecated API Migration Guide](https://kubernetes.io/docs/reference/using-api/deprecation-guide/) and the release announcement for newly deprecated or removed GVKs.
2. Cross-check `deprecatedIn`, `removedIn`, and `replacement` against the upstream `zz_generated.prerelease-lifecycle.go` or `types.go` deprecation notices for the target Kubernetes tag.
3. Update `utils/kubernetes/api_lifecycle_catalog.json`:
   - Advance `maxVersion` and `catalogVersion`.
   - Add new entries or update existing entries with verified `sourceRef` URLs.
4. Run `go test ./utils/kubernetes -run TestAPILifecycleCatalogIntegrity -race -count=1` and the full test suite (`make test`).
5. Update any `targetVersion` upper-bound assertions in `utils/kubernetes/api_lifecycle_test.go` and this doc.
