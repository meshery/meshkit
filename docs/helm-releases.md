# Helm releases: ApplyHelmChart and Meshery Operator deployment

`utils/kubernetes` applies Helm charts for the ecosystem. Meshery Server installs Meshery
Operator through `models/controllers` -> `applyOperatorHelmChart` -> `(*Client).ApplyHelmChart`
with `Action: INSTALL` and `UpgradeIfInstalled: true` (release `meshery-operator`, namespace
`meshery`). Model dependents go through `InstallHelmChartOnce` instead (see its Go doc); this page
covers `ApplyHelmChart`.

## Release state decides the action

With `INSTALL` and `UpgradeIfInstalled`, the **latest revision** of the release (Helm's
`Releases.Last`, which reads the full history in the namespace the action configuration is bound
to) decides what happens. Implementation: `planInstallOrUpgrade` and `recoverAbandonedRelease` in
`utils/kubernetes/helm-release-state.go`.

| Latest revision | Result |
| --- | --- |
| none | install |
| `deployed`, `failed`, `superseded` | upgrade (Helm upgrades from the last deployed revision, or from the failed or superseded one when none was ever deployed); except a `failed` revision MeshKit itself marked when recovering an abandoned `pending-install`, with no deployed revision: install with `Replace` again (below) |
| `uninstalled` (history kept) | install with `Replace` |
| `pending-install`, `pending-upgrade`, `pending-rollback`, started less than `PendingReleaseTimeout` ago | `ErrHelmReleasePending`; nothing changes |
| `pending-upgrade` or `pending-rollback`, started longer ago | the revision is marked `failed` (description says it was abandoned), then the release is upgraded |
| `pending-install`, started longer ago, with a deployed revision | the same: marked `failed`, then upgraded from the deployed revision |
| `pending-install`, started longer ago, with no deployed revision (an interrupted first install) | the revision is marked `failed`, then the install runs again with `Replace` |
| the same, longer ago, but `DryRun` | `ErrHelmReleasePending`; a dry run never writes the release record |
| any pending revision, with a negative `PendingReleaseTimeout` | `ErrHelmReleasePending`; recovery is turned off |
| `uninstalling`, or a status MeshKit does not know | `ErrHelmReleaseState`; nothing changes |

`PendingReleaseTimeout` defaults to `DefaultPendingReleaseTimeout` (10 minutes, twice
`DefaultHelmActionTimeout`, which is 5 minutes). The start of a pending operation is the revision's
`Info.LastDeployed`; a time in the future (clock skew) counts as just started.

### Why "mark failed, then upgrade" for an abandoned pending revision

A pending revision whose operation died (Meshery Server restarted mid-install, for example) blocks
the release forever: Helm's install refuses the name and Helm's upgrade refuses a pending release.
The alternatives considered:

- **Uninstall, then install.** Deletes every resource of the release (and, for a chart that ships
  CRDs as templates, every custom resource of those kinds) and takes the operator down. Rejected.
- **Roll back to the last deployed revision, then upgrade.** Two operations and two revisions to
  reach the requested chart, and impossible for a pending first install, which has no deployed
  revision to roll back to.
- **Mark the revision failed, then upgrade or reinstall (chosen).** Marking it failed is exactly
  what Helm records when an operation fails, and unblocks both of Helm's actions. When a revision
  was deployed before, and always after an interrupted upgrade or rollback (Helm supersedes the
  previous revision before it records the new one as deployed, so a crash in between leaves no
  deployed revision), Helm's upgrade continues from it. Only an interrupted install with no
  deployed revision runs again, with `Replace`, which Helm allows over a failed release: it
  adopts the resources the interrupted install created (they carry the release's ownership
  annotations), and, unlike an upgrade, runs the chart's install hooks and renders
  `.Release.IsInstall` as true. Recovery itself deletes nothing and it takes one operation, and the
  abandoned revision stays in `helm history`, failed, with a description saying why; the upgrade
  that follows an interrupted upgrade or rollback still prunes resources the new chart no longer
  contains, as any Helm upgrade does.

A release that is `failed` from the start (Helm itself recorded the failure) is still upgraded,
as `helm upgrade --install` does. The one exception keeps the reinstall choice across retries:
recovery marks the abandoned `pending-install` revision `failed` before the reinstall runs, and
Helm's install can return an error before it records a new revision (a values schema, template or
resource ownership error), leaving the marked revision latest. Its description
("Marked failed by MeshKit: the pending-install operation was abandoned...") is recognised, and
with no deployed revision the next call installs with `Replace` again, so the install hooks still
run instead of an upgrade quietly taking over.

### Hook timeouts and pending recovery

`ApplyHelmChartConfig.ActionTimeout` defaults to `DefaultHelmActionTimeout` (5 minutes), matching
the Helm CLI default, and applies to `INSTALL`, `UPGRADE`, and `UNINSTALL` (including calls
through `InstallHelmChartOnce`). Zero selects the default; a positive duration sets a custom
timeout; a negative duration disables MeshKit's overall deadline and restores Helm's legacy zero
SDK timeout.

In Helm v3.19.4, `Action.Timeout` is passed separately to each hook's `WatchUntilReady` and
`WaitForDelete` call, so sequential hooks can cumulatively outlive a per-wait timeout. In addition,
Helm's zero timeout means infinite wait for `WatchUntilReady` (via
`watchtools.ContextWithOptionalTimeout`) while `WaitForDelete` passes `0` directly to
`context.WithTimeout` and expires immediately. Consequently, a negative `ActionTimeout` does not
make delete-hook waits unbounded; those waits still expire immediately. MeshKit keeps Helm's exact
legacy zero value rather than substituting a multi-century timer on `WaitForDelete`, which would
change existing behavior and risk holding the release lock indefinitely on stuck finalizers. For
charts with hooks that legitimately run longer and rely on delete waits, pass a large positive
`ActionTimeout` (and raise `PendingReleaseTimeout` alongside it when automatic recovery is enabled).

MeshKit therefore sets `act.Timeout` explicitly **and** enforces a shared overall operation
deadline across all waits and mutations (`WatchUntilReady`, `WaitForDelete`, `Wait`, `WaitWithJobs`,
`WaitAndGetCompletedPodPhase`, and pre-checks before `Create`/`Update`/`UpdateThreeWayMerge`) by
wrapping `actionConfig.KubeClient` for the duration of `runHelmAction`. `WatchUntilReady` also
splits multi-kind resource lists into contiguous kind batches (matching Helm's `batchPerform`) so
each batch receives only the remaining budget and stops once the budget expires. Each wait receives
the minimum of its requested timeout and the remaining deadline budget. Once exhausted, subsequent
waits and the pre-checked `Create`/`Update`/`UpdateThreeWayMerge` calls fail immediately with
`context.DeadlineExceeded`. Delete calls are delegated so Helm can complete its cleanup, then
checked against the deadline when they succeed. If `act.Run` itself returns `nil` after Helm has
already persisted `deployed` or `uninstalled`, MeshKit returns `nil` rather than contradicting
cluster state with a timeout error; non-wait calls such as `Build`, `Get`, `IsReachable`, and
release-storage writes are not wrapped. Errors observed after the overall deadline are classified
as `ErrHelmActionTimeout` (covering both hook waits and slow resource API operations, with
remediations for raising `ActionTimeout` and inspecting hook or release workloads). Failures from
shorter SDK waits (such as Helm's fixed 60-second CRD wait) remain `ErrApplyHelmChart` while the
overall deadline has not elapsed.

`wrapKubeClientWithDeadline` preserves all five Helm optional interfaces (`InterfaceExt`,
`InterfaceThreeWayMerge`, `InterfaceLogs`, `InterfaceDeletionPropagation`, `InterfaceResources`)
when the base client implements all of them (as `*kube.Client` does), and preserves `InterfaceExt`
otherwise; partial subsets that omit any of the other four fall back to `Interface` +
`InterfaceExt`.

MeshKit enforces this deadline at the `kube.Interface` boundary rather than through Helm v3's
`RunWithContext` because Helm v3.19.4 does not cancel the underlying `performInstall` or
`releasingUpgrade` goroutines when the context expires: `Install.RunWithContext` can overwrite a
`failed` revision back to `deployed` after returning, and `Upgrade.RunWithContext` leaks its
worker goroutine on an unbuffered result channel (`rChan`) while mutating release status
concurrently. Clamping waits at `kube.Interface` lets Helm's own `failRelease` mark the timed-out
install or upgrade revision `failed` synchronously. (For `UNINSTALL`, Helm's `execHook` persists
`uninstalling` when a delete hook starts, so a timed-out delete hook leaves the release
`uninstalling`, which automatic pending-release recovery never touches. Non-wait API calls such as
`Create`, `Update`, `Delete`, and `Build` do not accept a `context.Context` in Helm's
`kube.Interface`, so a hung API request inside those calls remains bounded by the Kubernetes REST
client timeout.)

With the 5-minute default, `DefaultPendingReleaseTimeout` (10 minutes) gives wait-bounded
operations headroom, though it does not unconditionally eliminate overlap: because Helm's
`Create` and `Update` iterate over resources sequentially without a `context.Context`, a very large
chart with slow per-request API responses can still exceed `DefaultPendingReleaseTimeout`. Callers
operating large charts, raising `ActionTimeout`, or disabling it with a negative value should raise
`PendingReleaseTimeout` accordingly, or set `PendingReleaseTimeout` negative to disable automatic
pending-release recovery.

### Residual risk: concurrent operations

Helm records no owner, lease or heartbeat for an operation, and custom release labels are copied
into later revisions by the Helm CLI, so nothing in the release record says whether the process
running a pending operation is still alive. Elapsed time is the only signal. A MeshKit deployment
configured with an `ActionTimeout` longer than `PendingReleaseTimeout`, or another tool using a
longer Helm timeout, could still be running when its revision is marked failed. Callers in that
situation should raise `PendingReleaseTimeout`, or set it negative to turn the recovery off and get
`ErrHelmReleasePending` instead. Refusing to recover at all would bring back the original defect:
one interrupted install blocking every later deploy until someone runs Helm by hand.

An `uninstalling` release is not recovered: completing the uninstall deletes the release's
resources, which an install must not do on its own. The error tells the operator to finish it
with `helm uninstall`.

### Concurrency

Calls for one release (cluster host, namespace, name) are serialized within the process by the
same per-release lock `InstallHelmChartOnce` uses, and a chart source is downloaded under its own
lock. Across processes (several Meshery Server replicas, the Helm CLI), Helm's release record is
the only coordination, which is why a recently started pending revision is reported rather than
recovered.

### Other behavior

- `UPGRADE` runs against `cfg.ReleaseName` (the chart name was used before, which upgraded the
  wrong release whenever the two differed).
- `UPGRADE` keeps `MaxHistory` revisions, `DefaultHelmMaxHistory` (10, the Helm CLI default) when
  unset; a negative value keeps all of them. Without a limit, every redeploy added a Secret to the
  release namespace forever.
- `UNINSTALL` with a `ReleaseName` does not fetch the chart, so it works when the chart repository
  is unreachable.
- A downloaded chart is written to a temporary file and renamed into place, because an existing
  file at the download path is reused as is: a truncated download used to be reused forever.

## Errors

Each failure is reported once, with the code for what failed, so callers can map it to a cause
and remedy that fit:

| Code symbol (`utils/kubernetes`) | Raised when |
| --- | --- |
| `ErrHelmChartFetchCode` | the chart could not be located, downloaded or loaded |
| `ErrHelmClusterUnreachableCode` | `IsReachable` failed (API server unreachable, credentials rejected) |
| `ErrHelmReleaseStorageCode` | the action configuration could not be built, or the release record could not be read or written |
| `ErrHelmReleasePendingCode` | see the table above |
| `ErrHelmReleaseStateCode` | see the table above |
| `ErrHelmActionTimeoutCode` | a Helm install, upgrade or uninstall exceeded `ActionTimeout` (including cumulative sequential hook waits) |
| `ErrApplyHelmChartCode` | Helm's install, upgrade or uninstall itself failed |

The public error-code reference at `docs.meshery.io/reference/error-codes` is generated from
MeshKit's error registries by the `error-codes-updater` workflow.

`models/controllers` turns them into Meshery Operator errors (`classifyOperatorHelmError`):

| Helm error | Operator error |
| --- | --- |
| `ErrHelmReleasePending`, `ErrHelmReleaseState` | `ErrOperatorHelmReleaseState` |
| `ErrHelmClusterUnreachable`, `ErrHelmReleaseStorage` | `ErrOperatorClusterAccess` |
| `ErrHelmChartFetch` | `ErrOperatorChartFetch` |
| anything else, on deploy / undeploy | `ErrDeployController` / `ErrUndeployController` |

`Deploy` refused while the operator Deployment is still rolling out returns
`ErrOperatorDeploymentInProgress`. Every one of these errors is a `NewV3` error whose causes
and remediations describe that failure only; the wrapped error contributes its long description
(the instance text), never its own probable cause and remediation. Before this,
`ErrDeployController` blamed kubeconfig file permissions for every failure, including Helm
release-state conflicts.

## Tests

`utils/kubernetes/helm-action-timeout_test.go` covers action timeout defaults, custom and opt-out
settings, shared deadlines across waits and mutations, and timeout error classification.
`utils/kubernetes/helm-release-state_test.go` runs Helm's real actions against Helm's in-memory
storage driver (`driver.NewMemory`) and a fake Kubernetes client, for every release state above,
and checks the resulting history. `models/controllers/error_test.go` covers the classification
and the operator's `Deploy`/`Undeploy` error paths without a cluster.
