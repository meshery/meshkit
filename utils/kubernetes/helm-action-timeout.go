package kubernetes

import (
	"context"
	"io"
	"sync"
	"time"

	"helm.sh/helm/v3/pkg/kube"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/cli-runtime/pkg/resource"
)

// DefaultHelmActionTimeout matches the Helm CLI default timeout (5m). It sets both the explicit
// Helm SDK action timeout and the deadline enforced across waits and before resource mutations.
// Because Helm's Create/Update iterate over resources sequentially without a context, very large
// charts with slow API responses can still run past DefaultPendingReleaseTimeout (10m).
const DefaultHelmActionTimeout = 5 * time.Minute

func helmActionTimeout(cfg ApplyHelmChartConfig) time.Duration {
	switch {
	case cfg.ActionTimeout < 0:
		return 0
	case cfg.ActionTimeout == 0:
		return DefaultHelmActionTimeout
	default:
		return cfg.ActionTimeout
	}
}

func helmActionName(action HelmChartAction) string {
	switch action {
	case UPGRADE:
		return "upgrade"
	case UNINSTALL:
		return "uninstall"
	default:
		return "install"
	}
}

// deadlineBudget tracks the remaining wall-clock budget shared by every wait and mutation
// performed during a single Helm action. Enforcing the deadline at the kube.Interface boundary
// avoids Helm v3's RunWithContext cancellation bugs (background status overwrites in Install and
// an unbuffered channel goroutine leak in Upgrade) while ensuring sequential hooks and resource
// kind groups cannot cumulatively exceed ActionTimeout through wait calls.
type deadlineBudget struct {
	mu       sync.Mutex
	deadline time.Time
	now      func() time.Time
	expired  bool
}

func newDeadlineBudget(timeout time.Duration, now func() time.Time) *deadlineBudget {
	if now == nil {
		now = time.Now
	}
	return &deadlineBudget{
		deadline: now().Add(timeout),
		now:      now,
	}
}

func (b *deadlineBudget) remaining() (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.deadline.Sub(b.now())
	if rem <= 0 {
		b.expired = true
		return 0, false
	}
	return rem, true
}

func (b *deadlineBudget) check() error {
	if _, ok := b.remaining(); !ok {
		return context.DeadlineExceeded
	}
	return nil
}

// clamp returns the timeout to pass to an underlying wait, bounded by the remaining overall budget.
func (b *deadlineBudget) clamp(requested time.Duration) (time.Duration, error) {
	rem, ok := b.remaining()
	if !ok {
		return 0, context.DeadlineExceeded
	}
	if requested <= 0 || requested > rem {
		return rem, nil
	}
	return requested, nil
}

// recordWaitErr marks the budget expired only when the shared deadline has passed.
func (b *deadlineBudget) recordWaitErr(err error) {
	if err == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.now().Before(b.deadline) {
		b.expired = true
	}
}

func (b *deadlineBudget) isExpired() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.expired || !b.now().Before(b.deadline)
}

func resourceKind(info *resource.Info) string {
	if info == nil || info.Object == nil {
		return ""
	}
	return info.Object.GetObjectKind().GroupVersionKind().Kind
}

// splitResourceGroupsByKind mirrors Helm's batchPerform grouping so each contiguous kind batch
// receives only the remaining deadline budget and stops once the budget expires.
func splitResourceGroupsByKind(resources kube.ResourceList) []kube.ResourceList {
	if len(resources) == 0 {
		return nil
	}
	var groups []kube.ResourceList
	for _, info := range resources {
		kind := resourceKind(info)
		if len(groups) == 0 || resourceKind(groups[len(groups)-1][0]) != kind {
			groups = append(groups, kube.ResourceList{info})
			continue
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], info)
	}
	return groups
}

type deadlineKubeClient struct {
	base   kube.Interface
	budget *deadlineBudget
}

type deadlineKubeClientExt struct {
	*deadlineKubeClient
	ext kube.InterfaceExt
}

type deadlineKubeClientFull struct {
	*deadlineKubeClientExt
	twm     kube.InterfaceThreeWayMerge
	logs    kube.InterfaceLogs
	delProp kube.InterfaceDeletionPropagation
	res     kube.InterfaceResources
}

// wrapKubeClientWithDeadline wraps base with deadline enforcement. Because Go does not support
// dynamic interface composition, it preserves all five Helm optional interfaces when base
// implements all of them (as *kube.Client does), and otherwise preserves only InterfaceExt (when
// implemented) alongside kube.Interface. Partial subsets omitting any of the other four optional
// interfaces fall back to kube.Interface (plus InterfaceExt if implemented).
func wrapKubeClientWithDeadline(base kube.Interface, budget *deadlineBudget) kube.Interface {
	if base == nil || budget == nil {
		return base
	}
	core := &deadlineKubeClient{base: base, budget: budget}
	ext, hasExt := base.(kube.InterfaceExt)
	if !hasExt {
		return core
	}
	extWrapper := &deadlineKubeClientExt{deadlineKubeClient: core, ext: ext}
	twm, hasTWM := base.(kube.InterfaceThreeWayMerge)
	logs, hasLogs := base.(kube.InterfaceLogs)
	delProp, hasDelProp := base.(kube.InterfaceDeletionPropagation)
	res, hasRes := base.(kube.InterfaceResources)
	if hasTWM && hasLogs && hasDelProp && hasRes {
		return &deadlineKubeClientFull{
			deadlineKubeClientExt: extWrapper,
			twm:                   twm,
			logs:                  logs,
			delProp:               delProp,
			res:                   res,
		}
	}
	return extWrapper
}

func (c *deadlineKubeClient) Create(resources kube.ResourceList) (*kube.Result, error) {
	if err := c.budget.check(); err != nil {
		return nil, err
	}
	res, err := c.base.Create(resources)
	if err == nil {
		err = c.budget.check()
	}
	return res, err
}

func (c *deadlineKubeClient) Wait(resources kube.ResourceList, timeout time.Duration) error {
	waitTimeout, err := c.budget.clamp(timeout)
	if err != nil {
		return err
	}
	err = c.base.Wait(resources, waitTimeout)
	c.budget.recordWaitErr(err)
	if err == nil {
		err = c.budget.check()
	}
	return err
}

func (c *deadlineKubeClient) WaitWithJobs(resources kube.ResourceList, timeout time.Duration) error {
	waitTimeout, err := c.budget.clamp(timeout)
	if err != nil {
		return err
	}
	err = c.base.WaitWithJobs(resources, waitTimeout)
	c.budget.recordWaitErr(err)
	if err == nil {
		err = c.budget.check()
	}
	return err
}

func (c *deadlineKubeClient) Delete(resources kube.ResourceList) (*kube.Result, []error) {
	res, errs := c.base.Delete(resources)
	if len(errs) == 0 {
		if err := c.budget.check(); err != nil {
			errs = append(errs, err)
		}
	}
	return res, errs
}

func (c *deadlineKubeClient) WatchUntilReady(resources kube.ResourceList, timeout time.Duration) error {
	groups := splitResourceGroupsByKind(resources)
	if len(groups) == 0 {
		waitTimeout, err := c.budget.clamp(timeout)
		if err != nil {
			return err
		}
		err = c.base.WatchUntilReady(resources, waitTimeout)
		c.budget.recordWaitErr(err)
		if err == nil {
			err = c.budget.check()
		}
		return err
	}

	for _, group := range groups {
		waitTimeout, err := c.budget.clamp(timeout)
		if err != nil {
			return err
		}
		if err = c.base.WatchUntilReady(group, waitTimeout); err != nil {
			c.budget.recordWaitErr(err)
			return err
		}
		if err = c.budget.check(); err != nil {
			return err
		}
	}
	return nil
}

func (c *deadlineKubeClient) Update(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	if err := c.budget.check(); err != nil {
		return nil, err
	}
	res, err := c.base.Update(original, target, force)
	if err == nil {
		err = c.budget.check()
	}
	return res, err
}

func (c *deadlineKubeClient) Build(reader io.Reader, validate bool) (kube.ResourceList, error) {
	return c.base.Build(reader, validate)
}

func (c *deadlineKubeClient) WaitAndGetCompletedPodPhase(name string, timeout time.Duration) (v1.PodPhase, error) {
	waitTimeout, err := c.budget.clamp(timeout)
	if err != nil {
		return v1.PodUnknown, err
	}
	phase, err := c.base.WaitAndGetCompletedPodPhase(name, waitTimeout)
	c.budget.recordWaitErr(err)
	if err == nil {
		err = c.budget.check()
	}
	return phase, err
}

func (c *deadlineKubeClient) IsReachable() error {
	return c.base.IsReachable()
}

func (c *deadlineKubeClientExt) WaitForDelete(resources kube.ResourceList, timeout time.Duration) error {
	waitTimeout, err := c.budget.clamp(timeout)
	if err != nil {
		return err
	}
	err = c.ext.WaitForDelete(resources, waitTimeout)
	c.budget.recordWaitErr(err)
	if err == nil {
		err = c.budget.check()
	}
	return err
}

func (c *deadlineKubeClientFull) UpdateThreeWayMerge(original, target kube.ResourceList, force bool) (*kube.Result, error) {
	if err := c.budget.check(); err != nil {
		return nil, err
	}
	res, err := c.twm.UpdateThreeWayMerge(original, target, force)
	if err == nil {
		err = c.budget.check()
	}
	return res, err
}

func (c *deadlineKubeClientFull) GetPodList(namespace string, listOptions metav1.ListOptions) (*v1.PodList, error) {
	return c.logs.GetPodList(namespace, listOptions)
}

func (c *deadlineKubeClientFull) OutputContainerLogsForPodList(podList *v1.PodList, namespace string, writerFunc func(namespace, pod, container string) io.Writer) error {
	return c.logs.OutputContainerLogsForPodList(podList, namespace, writerFunc)
}

func (c *deadlineKubeClientFull) DeleteWithPropagationPolicy(resources kube.ResourceList, policy metav1.DeletionPropagation) (*kube.Result, []error) {
	res, errs := c.delProp.DeleteWithPropagationPolicy(resources, policy)
	if len(errs) == 0 {
		if err := c.budget.check(); err != nil {
			errs = append(errs, err)
		}
	}
	return res, errs
}

func (c *deadlineKubeClientFull) Get(resources kube.ResourceList, related bool) (map[string][]runtime.Object, error) {
	return c.res.Get(resources, related)
}

func (c *deadlineKubeClientFull) BuildTable(reader io.Reader, validate bool) (kube.ResourceList, error) {
	return c.res.BuildTable(reader, validate)
}
