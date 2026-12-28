# Applying Kubernetes manifests

`ApplyManifest` retains its create, update and delete behavior by default. Call
`ApplyManifestContext(ctx, contents, opts)` to cancel discovery, namespace setup
and resource requests. Cancellation always stops subsequent documents, including
when `IgnoreErrors` is enabled.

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

`DryRun: true` sends `dryRun=All` on the resource and namespace writes. Nothing
persists. A namespace preview does not create a usable namespace for subsequent
requests, so the resource preview can fail if its namespace does not exist.
Likewise previewing a CRD does not install it for later custom resources.
Successful live CRD applies retain discovery refresh for following resources.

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
