# Applying Kubernetes manifests

`ApplyManifest` retains its create, update and delete behavior by default. Call
`ApplyManifestContext(ctx, contents, opts)` to cancel discovery, namespace setup
and resource requests. Cancellation always stops subsequent documents, including
when `IgnoreErrors` is enabled. A completed final write retains its success or
specific API error if cancellation arrives after the response is read.
`ApplyManifestContext` returns only an error, matching `ApplyManifest`.
Client-local timeouts and cancellations follow `IgnoreErrors` while the caller’s
context remains active.

For namespaced resources, create, update and delete use `ApplyOptions.Namespace`
when it is nonempty. Otherwise, they use the namespace in the manifest.
For example, setting `Namespace: "a"` and `Delete: true` deletes the resource
in `a` even if the manifest specifies `default`. For creates and updates, MeshKit
attempts to create the namespace if it is missing. Deletes and operations
on cluster-scoped resources skip namespace creation.

## Server-Side Apply

```go
err := client.ApplyManifestContext(ctx, manifest, kubernetes.ApplyOptions{
    ServerSideApply: true,
    FieldManager: "meshery",
})
```

SSA sends one apply PATCH for each named resource. Discovery and namespace setup
are additional requests. It upserts regardless of `Update`. `Delete` cannot be
combined with SSA. FieldManager defaults to `meshkit`. Choose a stable manager
name for each workflow. DryRun, ForceConflicts and FieldManager require SSA.
Callers need Kubernetes permissions for patch and, when creating, create.
Namespace creation is attempted when needed, with existing restricted namespace
credentials allowed through to the resource operation.

For namespaced resources, SSA chooses the namespace in this order. A nonempty
`ApplyOptions.Namespace` overrides the manifest namespace. Otherwise, SSA uses
the manifest namespace, then `default` if neither supplies one. The chosen
namespace is used in both the request URL and the object. Cluster-scoped
resources ignore the option and have any manifest namespace removed.

`DryRun: true` sends `dryRun=All` on the resource and namespace writes. Nothing
persists. A namespace preview does not create a usable namespace for subsequent
requests, so the resource preview can fail if its namespace does not exist.
Likewise previewing a CRD does not install it for later custom resources.
Successful live CRD applies refresh discovery for following resources. Discovery
waits only for versions declared served by the applied CRD. Requests for an
unserved or undeclared version skip polling and immediately return either their
group/version's recorded discovery error or a mapping error. For served
versions, transient refresh failures and missing mappings are retried until the
API is available or the caller cancels or reaches its deadline. Set a context deadline
to bound this wait. The legacy wrapper uses a background context with no deadline.
Partial discovery failures are retained for subsequent documents: a missing mapping
returns its group/version’s discovery error, while unrelated valid mappings remain usable.
Permanent discovery authentication, authorization and bad-request errors return
immediately. On cancellation or deadline expiry, the error also retains the last discovery
refresh failure, if one occurred. Cancellation also interrupts discovery while
it waits for a rate-limiter token. The caller’s shared rate limit stays in effect.

Conflicts return the original Kubernetes HTTP 409 status, with document and
resource identity. Use `apierrors.IsConflict(err)` or `errors.As` to inspect the
status and its causes. Kubernetes provides conflicting fields and manager details
in these causes. `ForceConflicts: true` explicitly takes conflicting ownership.
Force cannot bypass immutable-field validation. No forced retry occurs
implicitly. IgnoreErrors skips ordinary document failures and suppresses their
errors, as in the legacy API.

## Migrating existing resources

On the first SSA request, omitted values that the new manager never owned remain
in the object. This includes environment variables created through legacy apply.
Remove such a value explicitly, for example

```sh
kubectl -n demo set env deployment/web --containers=app LEGACY-
```

Reapply through SSA to verify the intended state. On subsequent applies, omitting
a field owned solely by the same SSA manager removes it or restores its default.
Fields still owned by another manager remain. Do not change manager names between
redeployments expecting omission to remove values owned by the previous manager.

## Testing

Run package tests with `go test -race ./utils/kubernetes`. To exercise actual
Kubernetes field ownership, set `MESHKIT_SSA_KUBECONFIG` to a disposable cluster's
kubeconfig and run `go test ./utils/kubernetes -run TestApplyManifestSSAIntegration`.
The integration test creates and deletes a unique namespace with the prefix
`meshkit-ssa-test-`.

## Legacy redeploys and cancellation

With `Update: true`, you can reapply a Service manifest that specifies the
same `spec.clusterIP` to change its ports or selector. Kubernetes can reject
the create request because the IP is already allocated. If this is the only
validation error, MeshKit checks that the Service with the same name and
namespace owns that IP. If the manifest also sets `spec.clusterIPs`, the
entire list must match the live Service in order. A failed lookup, a missing
`spec.clusterIP`, or an address mismatch leaves the original create error
intact. Malformed IP lists and multiple validation errors do not trigger a
replacement.

Update mode clears the manifest's `metadata.resourceVersion` before creation.
The replacement uses the version from the lookup, so a concurrent change
between the lookup and the update causes a conflict.

When a create-only CRD request returns AlreadyExists, MeshKit defers reading
the live CRD until a subsequent resource in the same manifest encounters a
missing discovery mapping for that kind, then uses the live CRD's served
versions for discovery. A failed live read leaves the deferred reference in
place so later same-kind documents can retry it. Versions declared only in the
unapplied manifest do not enter publication polling. Standalone CRD redeploys
and resources whose mappings are already discoverable do not issue a live CRD
read or require get permission on the CRD. Successfully written CRDs record the
server-returned object's served versions and retain publication retries.

Caller cancellation and deadlines apply directly to discovery and legacy
create, replace, delete, and get requests—including rate-limiter waits and
`Retry-After` retry delays—preserving caller deadline errors. Existing limiter
token accounting and configured QPS/burst values are preserved.
