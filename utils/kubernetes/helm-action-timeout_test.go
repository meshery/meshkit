package kubernetes

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	meshkiterrors "github.com/meshery/meshkit/errors"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/kube"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.now = c.now.Add(d)
}

type hookWaitRecorder struct {
	*kubefake.PrintingKubeClient
	waits       []time.Duration
	deleteWaits []time.Duration
	createCalls int
	updateCalls int
	twmCalls    int
	clock       *fakeClock
	// watchDurations and deleteDurations are consumed in order by WatchUntilReady and
	// WaitForDelete calls respectively when non-empty.
	watchDurations  []time.Duration
	watchIndex      int
	deleteDurations []time.Duration
	deleteIndex     int
	err             error
	deleteErr       error
}

func (r *hookWaitRecorder) Create(resources kube.ResourceList) (*kube.Result, error) {
	r.createCalls++
	return r.PrintingKubeClient.Create(resources)
}

func (r *hookWaitRecorder) Update(orig, target kube.ResourceList, force bool) (*kube.Result, error) {
	r.updateCalls++
	return r.PrintingKubeClient.Update(orig, target, force)
}

func (r *hookWaitRecorder) runStep(timeout time.Duration, durations []time.Duration, idx *int, fallback error) error {
	if *idx < len(durations) {
		dur := durations[*idx]
		*idx++
		if timeout > 0 && dur > timeout {
			if r.clock != nil {
				r.clock.Advance(timeout)
			}
			return context.DeadlineExceeded
		}
		if r.clock != nil {
			r.clock.Advance(dur)
		}
		return nil
	}
	return fallback
}

func (r *hookWaitRecorder) Wait(_ kube.ResourceList, timeout time.Duration) error {
	r.waits = append(r.waits, timeout)
	return r.runStep(timeout, r.watchDurations, &r.watchIndex, r.err)
}

func (r *hookWaitRecorder) WatchUntilReady(_ kube.ResourceList, timeout time.Duration) error {
	r.waits = append(r.waits, timeout)
	return r.runStep(timeout, r.watchDurations, &r.watchIndex, r.err)
}

func (r *hookWaitRecorder) WaitForDelete(_ kube.ResourceList, timeout time.Duration) error {
	r.deleteWaits = append(r.deleteWaits, timeout)
	return r.runStep(timeout, r.deleteDurations, &r.deleteIndex, r.deleteErr)
}

func chartWithTimeoutHooks() *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{Name: "example", Version: "1.0.0", APIVersion: "v2"},
		Templates: []*chart.File{
			{Name: "templates/configmap.yaml", Data: []byte(`apiVersion: v1
kind: ConfigMap
metadata:
  name: example-cm
data:
  key: value
`)},
			{Name: "templates/job.yaml", Data: []byte(`apiVersion: batch/v1
kind: Job
metadata:
  name: setup
  annotations:
    helm.sh/hook: pre-install,post-install,pre-upgrade,post-upgrade,pre-delete,post-delete
`)},
		},
	}
}

func chartWithDeletePolicyHook() *chart.Chart {
	return &chart.Chart{
		Metadata: &chart.Metadata{Name: "example", Version: "1.0.0", APIVersion: "v2"},
		Templates: []*chart.File{{Name: "templates/job.yaml", Data: []byte(`apiVersion: batch/v1
kind: Job
metadata:
  name: cleanup
  annotations:
    helm.sh/hook: pre-install,post-install
    helm.sh/hook-delete-policy: hook-succeeded
`)}},
	}
}

func TestHelmActionHookTimeout(t *testing.T) {
	for _, tc := range []struct {
		name             string
		configured, want time.Duration
	}{
		{"default", 0, DefaultHelmActionTimeout},
		{"long hooks", 15 * time.Minute, 15 * time.Minute},
		{"legacy opt-out", -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ac, _ := memoryActionConfig()
			clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
			client := &hookWaitRecorder{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}, clock: clock}
			ac.KubeClient = client
			cfg := ApplyHelmChartConfig{Namespace: "default", ReleaseName: "example", ActionTimeout: tc.configured}
			for _, op := range []HelmChartAction{INSTALL, UPGRADE, UNINSTALL} {
				client.waits = nil
				client.deleteWaits = nil
				if err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: op}, chartWithTimeoutHooks(), clock.Now); err != nil {
					t.Fatalf("action %v unexpected error: %v", op, err)
				}
				if !slices.Equal(client.waits, []time.Duration{tc.want, tc.want}) {
					t.Fatalf("action %v: waits %v, want %v per hook", op, client.waits, tc.want)
				}
				if !slices.Equal(client.deleteWaits, []time.Duration{tc.want, tc.want}) {
					t.Fatalf("action %v: deleteWaits %v, want %v per hook", op, client.deleteWaits, tc.want)
				}
			}
		})
	}
}

func TestHelmActionSequentialHooksEnforceCumulativeDeadline(t *testing.T) {
	for _, op := range []HelmChartAction{INSTALL, UPGRADE} {
		t.Run(helmActionName(op), func(t *testing.T) {
			ac, store := memoryActionConfig()
			if op == UPGRADE {
				// Seed an existing deployed release so UPGRADE has a baseline revision.
				if err := store.Create(&release.Release{
					Name: "example", Namespace: "default", Version: 1,
					Info:  &release.Info{Status: release.StatusDeployed},
					Chart: chartWithTimeoutHooks(),
				}); err != nil {
					t.Fatalf("seed release: %v", err)
				}
			}

			clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
			client := &hookWaitRecorder{
				PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
				clock:              clock,
				// Each hook takes 3m (individually under the 5m per-wait timeout),
				// but together they take 6m and exceed the 5m overall deadline.
				watchDurations: []time.Duration{3 * time.Minute, 3 * time.Minute},
			}
			ac.KubeClient = client
			origClient := ac.KubeClient

			cfg := ApplyHelmChartConfig{
				Namespace:     "default",
				ReleaseName:   "example",
				ActionTimeout: 5 * time.Minute,
			}

			err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: op}, chartWithTimeoutHooks(), clock.Now)
			if err == nil {
				t.Fatal("expected cumulative operation deadline error, got nil")
			}
			if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
				t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
			}
			remedy := meshkiterrors.GetRemedy(err)
			if !strings.Contains(remedy, "ActionTimeout") || !strings.Contains(strings.ToLower(err.Error()), "hook") {
				t.Fatalf("error %q / remedy %q should name hook wait and ActionTimeout", err, remedy)
			}
			// First hook gets 5m; second hook is clamped to the remaining 2m budget.
			wantWaits := []time.Duration{5 * time.Minute, 2 * time.Minute}
			if !slices.Equal(client.waits, wantWaits) {
				t.Fatalf("hook waits = %v, want %v", client.waits, wantWaits)
			}
			// Caller's actionConfig.KubeClient must be restored.
			if ac.KubeClient != origClient {
				t.Fatal("actionConfig.KubeClient was not restored after runHelmAction")
			}
			// Helm marks the timed-out revision failed, not stuck pending.
			rel, storeErr := store.Last(cfg.ReleaseName)
			if storeErr != nil {
				t.Fatalf("store.Last: %v", storeErr)
			}
			if rel.Info.Status != release.StatusFailed {
				t.Fatalf("latest revision status = %v, want %v", rel.Info.Status, release.StatusFailed)
			}
		})
	}
}

type fullFakeKubeClient struct {
	*hookWaitRecorder
}

func (f *fullFakeKubeClient) UpdateThreeWayMerge(orig, target kube.ResourceList, force bool) (*kube.Result, error) {
	f.twmCalls++
	return f.PrintingKubeClient.Update(orig, target, force)
}

func TestHelmActionBudgetExhaustedStopsInstall(t *testing.T) {
	ac, store := memoryActionConfig()
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	client := &hookWaitRecorder{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		// Pre-install hook uses the entire 5m deadline budget and succeeds right at t=5m.
		watchDurations: []time.Duration{5 * time.Minute},
	}
	ac.KubeClient = client

	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: 5 * time.Minute,
	}

	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
	}
	rel, storeErr := store.Last(cfg.ReleaseName)
	if storeErr != nil {
		t.Fatalf("store.Last: %v", storeErr)
	}
	if rel.Info.Status != release.StatusFailed {
		t.Fatalf("latest revision status = %v, want %v", rel.Info.Status, release.StatusFailed)
	}
}

func TestDeadlineKubeClientRejectsMutationsAfterExpiry(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	base := &fullFakeKubeClient{
		hookWaitRecorder: &hookWaitRecorder{
			PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
			clock:              clock,
		},
	}
	budget := newDeadlineBudget(5*time.Minute, clock.Now)
	wrapped := wrapKubeClientWithDeadline(base, budget)
	clock.Advance(5 * time.Minute)

	resources := kube.ResourceList{
		{Name: "example-cm", Object: &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}}},
	}

	if _, err := wrapped.Create(resources); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Create() error = %v, want context.DeadlineExceeded", err)
	}
	if _, err := wrapped.Update(nil, resources, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Update() error = %v, want context.DeadlineExceeded", err)
	}
	twm, ok := wrapped.(kube.InterfaceThreeWayMerge)
	if !ok {
		t.Fatal("wrapped full client should preserve kube.InterfaceThreeWayMerge")
	}
	if _, err := twm.UpdateThreeWayMerge(nil, resources, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("UpdateThreeWayMerge() error = %v, want context.DeadlineExceeded", err)
	}
	if base.createCalls != 0 || base.updateCalls != 0 || base.twmCalls != 0 {
		t.Fatalf("underlying mutation called after expiry: create=%d update=%d twm=%d",
			base.createCalls, base.updateCalls, base.twmCalls)
	}
	if !budget.isExpired() {
		t.Fatal("budget should be marked expired")
	}
}

type advancingDeleteClient struct {
	*fullFakeKubeClient
	clock   *fakeClock
	advance time.Duration
	deletes int
}

func (a *advancingDeleteClient) Delete(kube.ResourceList) (*kube.Result, []error) {
	a.deletes++
	a.clock.Advance(a.advance)
	return &kube.Result{}, nil
}

func (a *advancingDeleteClient) DeleteWithPropagationPolicy(kube.ResourceList, metav1.DeletionPropagation) (*kube.Result, []error) {
	a.deletes++
	a.clock.Advance(a.advance)
	return &kube.Result{}, nil
}

func TestDeadlineKubeClientDeleteAfterExpiry(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(kube.Interface) (*kube.Result, []error)
	}{
		{
			name: "Delete",
			call: func(client kube.Interface) (*kube.Result, []error) {
				return client.Delete(nil)
			},
		},
		{
			name: "DeleteWithPropagationPolicy",
			call: func(client kube.Interface) (*kube.Result, []error) {
				delProp, ok := client.(kube.InterfaceDeletionPropagation)
				if !ok {
					t.Fatal("wrapped full client should preserve kube.InterfaceDeletionPropagation")
				}
				return delProp.DeleteWithPropagationPolicy(nil, metav1.DeletePropagationForeground)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
			base := &advancingDeleteClient{
				fullFakeKubeClient: &fullFakeKubeClient{
					hookWaitRecorder: &hookWaitRecorder{
						PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
						clock:              clock,
					},
				},
				clock:   clock,
				advance: 6 * time.Minute,
			}
			budget := newDeadlineBudget(5*time.Minute, clock.Now)
			wrapped := wrapKubeClientWithDeadline(base, budget)

			res, errs := tc.call(wrapped)
			if res == nil {
				t.Fatal("delete result should be preserved")
			}
			if len(errs) != 1 || !errors.Is(errs[0], context.DeadlineExceeded) {
				t.Fatalf("delete errors = %v, want context.DeadlineExceeded", errs)
			}
			if !budget.isExpired() {
				t.Fatal("budget should be marked expired")
			}
		})
	}
}

func TestDeadlineKubeClientWatchBatchesShareDeadline(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	base := &hookWaitRecorder{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		watchDurations:     []time.Duration{3 * time.Minute, 3 * time.Minute, time.Minute},
	}
	budget := newDeadlineBudget(5*time.Minute, clock.Now)
	wrapped := wrapKubeClientWithDeadline(base, budget)

	resources := kube.ResourceList{
		{Name: "pod-a", Object: &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}}},
		{Name: "pod-b", Object: &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}}},
		{Name: "cm-a", Object: &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}}},
		{Name: "pod-c", Object: &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}}},
	}

	err := wrapped.WatchUntilReady(resources, 5*time.Minute)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded", err)
	}
	// Pod group (pod-a + pod-b) gets 5m and finishes at 3m; ConfigMap group gets remaining 2m
	// and times out at 5m; the third Pod group must not start.
	wantWaits := []time.Duration{5 * time.Minute, 2 * time.Minute}
	if !slices.Equal(base.waits, wantWaits) {
		t.Fatalf("batch waits = %v, want %v", base.waits, wantWaits)
	}
	if !budget.isExpired() {
		t.Fatal("budget should be marked expired")
	}
}

func TestDeadlineKubeClientWatchStopsAfterBatchFailure(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	watchErr := errors.New("watch failed")
	base := &hookWaitRecorder{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		err:                watchErr,
	}
	budget := newDeadlineBudget(5*time.Minute, clock.Now)
	wrapped := wrapKubeClientWithDeadline(base, budget)
	resources := kube.ResourceList{
		{Name: "pod-a", Object: &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}}},
		{Name: "cm-a", Object: &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}}},
	}

	if err := wrapped.WatchUntilReady(resources, 5*time.Minute); !errors.Is(err, watchErr) {
		t.Fatalf("WatchUntilReady() error = %v, want %v", err, watchErr)
	}
	if !slices.Equal(base.waits, []time.Duration{5 * time.Minute}) {
		t.Fatalf("batch waits = %v, want only the first batch [5m]", base.waits)
	}

	actionClock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	actionClient := &advancingErrClient{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              actionClock,
		advance:            time.Minute,
		err:                watchErr,
	}
	ac, _ := memoryActionConfig()
	ac.KubeClient = actionClient
	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: 5 * time.Minute,
	}

	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), actionClock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrApplyHelmChartCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrApplyHelmChartCode)
	}
}

func TestShorterSDKWaitFailureNotClassifiedAsActionTimeout(t *testing.T) {
	t.Run("shorter SDK wait", func(t *testing.T) {
		clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
		base := &hookWaitRecorder{
			PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
			clock:              clock,
			watchDurations:     []time.Duration{time.Minute + time.Second},
		}
		budget := newDeadlineBudget(5*time.Minute, clock.Now)
		wrapped := wrapKubeClientWithDeadline(base, budget)
		err := wrapped.Wait(nil, time.Minute)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Wait() error = %v, want context.DeadlineExceeded", err)
		}
		if !slices.Equal(base.waits, []time.Duration{time.Minute}) {
			t.Fatalf("SDK wait = %v, want [1m]", base.waits)
		}
		if budget.isExpired() {
			t.Fatal("a shorter SDK wait failure must not expire the 5m action budget")
		}
	})

	for _, tc := range []struct {
		name     string
		advances []time.Duration
		errs     []error
		waits    []time.Duration
	}{
		{
			name:     "SDK wait fails before action deadline",
			advances: []time.Duration{time.Minute},
			errs:     []error{context.DeadlineExceeded},
			waits:    []time.Duration{5 * time.Minute},
		},
		{
			name:     "clamped wait fails before action deadline",
			advances: []time.Duration{time.Minute, 10 * time.Second},
			errs:     []error{nil, context.DeadlineExceeded},
			waits:    []time.Duration{5 * time.Minute, 4 * time.Minute},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
			base := &advancingErrClient{
				PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
				clock:              clock,
				advances:           tc.advances,
				errs:               tc.errs,
			}
			ac, _ := memoryActionConfig()
			ac.KubeClient = base
			cfg := ApplyHelmChartConfig{
				Namespace:     "default",
				ReleaseName:   "example",
				ActionTimeout: 5 * time.Minute,
			}

			err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now)
			if got := meshkiterrors.GetCode(err); got != ErrApplyHelmChartCode {
				t.Fatalf("error code = %q (%v), want %q", got, err, ErrApplyHelmChartCode)
			}
			if !slices.Equal(base.waits, tc.waits) {
				t.Fatalf("SDK waits = %v, want %v", base.waits, tc.waits)
			}
		})
	}
}

type advancingErrClient struct {
	*kubefake.PrintingKubeClient
	clock     *fakeClock
	advance   time.Duration
	err       error
	advances  []time.Duration
	errs      []error
	waits     []time.Duration
	callIndex int
}

func (a *advancingErrClient) WatchUntilReady(_ kube.ResourceList, timeout time.Duration) error {
	a.waits = append(a.waits, timeout)
	advance, err := a.advance, a.err
	if a.callIndex < len(a.advances) {
		advance = a.advances[a.callIndex]
	}
	if a.callIndex < len(a.errs) {
		err = a.errs[a.callIndex]
	}
	a.callIndex++
	a.clock.Advance(advance)
	return err
}

type advancingSuccessClient struct {
	*kubefake.PrintingKubeClient
	clock     *fakeClock
	advances  []time.Duration
	callIndex int
}

func (a *advancingSuccessClient) WatchUntilReady(_ kube.ResourceList, _ time.Duration) error {
	if a.callIndex < len(a.advances) {
		a.clock.Advance(a.advances[a.callIndex])
		a.callIndex++
	}
	return nil
}

type advancingMutationClient struct {
	*fullFakeKubeClient
	clock   *fakeClock
	advance time.Duration
}

func (a *advancingMutationClient) resultAfterDeadline() (*kube.Result, error) {
	a.clock.Advance(a.advance)
	return &kube.Result{}, nil
}

func (a *advancingMutationClient) Create(kube.ResourceList) (*kube.Result, error) {
	return a.resultAfterDeadline()
}

func (a *advancingMutationClient) Update(kube.ResourceList, kube.ResourceList, bool) (*kube.Result, error) {
	return a.resultAfterDeadline()
}

func (a *advancingMutationClient) UpdateThreeWayMerge(kube.ResourceList, kube.ResourceList, bool) (*kube.Result, error) {
	return a.resultAfterDeadline()
}

func TestWatchInterruptedAtDeadlineClassifiedAsActionTimeout(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	interruptedErr := errors.New("timed out waiting for the condition")
	base := &advancingErrClient{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		advance:            5 * time.Minute,
		err:                interruptedErr,
	}
	ac, _ := memoryActionConfig()
	ac.KubeClient = base
	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: 5 * time.Minute,
	}

	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
	}
}

func TestSuccessfulFinalHookWatchAfterDeadlineFailsRelease(t *testing.T) {
	ac, store := memoryActionConfig()
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	client := &advancingSuccessClient{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		// The pre-install hook completes in 1m; the final post-install hook
		// returns success only after crossing the 5m action deadline.
		advances: []time.Duration{time.Minute, 5 * time.Minute},
	}
	ac.KubeClient = client
	origClient := ac.KubeClient
	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: 5 * time.Minute,
	}

	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
	}
	if ac.KubeClient != origClient {
		t.Fatal("actionConfig.KubeClient was not restored after runHelmAction")
	}
	rel, storeErr := store.Last(cfg.ReleaseName)
	if storeErr != nil {
		t.Fatalf("store.Last: %v", storeErr)
	}
	if rel.Info.Status != release.StatusFailed {
		t.Fatalf("latest revision status = %v, want %v", rel.Info.Status, release.StatusFailed)
	}
}

func TestSuccessfulMutationsAfterDeadlineReturnResultAndTimeout(t *testing.T) {
	resources := kube.ResourceList{
		{Name: "example-cm", Object: &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}}},
	}
	for _, method := range []string{"Create", "Update", "UpdateThreeWayMerge"} {
		t.Run(method, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
			base := &advancingMutationClient{
				fullFakeKubeClient: &fullFakeKubeClient{
					hookWaitRecorder: &hookWaitRecorder{
						PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
					},
				},
				clock:   clock,
				advance: 6 * time.Minute,
			}
			budget := newDeadlineBudget(5*time.Minute, clock.Now)
			wrapped := wrapKubeClientWithDeadline(base, budget)

			var result *kube.Result
			var err error
			switch method {
			case "Create":
				result, err = wrapped.Create(resources)
			case "Update":
				result, err = wrapped.Update(nil, resources, false)
			case "UpdateThreeWayMerge":
				twm, ok := wrapped.(kube.InterfaceThreeWayMerge)
				if !ok {
					t.Fatal("wrapped client does not implement kube.InterfaceThreeWayMerge")
				}
				result, err = twm.UpdateThreeWayMerge(nil, resources, false)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s() error = %v, want context.DeadlineExceeded", method, err)
			}
			if result == nil {
				t.Fatalf("%s() result = nil, want delegated result preserved", method)
			}
			if !budget.isExpired() {
				t.Fatal("budget should be marked expired")
			}
		})
	}
}

func TestHelmActionWaitForDeleteSharesOverallDeadline(t *testing.T) {
	ac, _ := memoryActionConfig()
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	client := &hookWaitRecorder{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		// pre-install WatchUntilReady (3m), pre-install WaitForDelete (1m),
		// post-install WatchUntilReady (2m -> exceeds remaining 1m).
		// Note: Helm defaults hook delete policy to hook-succeeded here, so no before-hook-creation delete runs.
		watchDurations:  []time.Duration{3 * time.Minute, 2 * time.Minute},
		deleteDurations: []time.Duration{time.Minute},
	}
	ac.KubeClient = client

	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: 5 * time.Minute,
	}

	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithDeletePolicyHook(), clock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
	}
	if !slices.Equal(client.waits, []time.Duration{5 * time.Minute, time.Minute}) {
		t.Fatalf("WatchUntilReady waits = %v, want [5m 1m]", client.waits)
	}
	if !slices.Equal(client.deleteWaits, []time.Duration{2 * time.Minute}) {
		t.Fatalf("WaitForDelete waits = %v, want [2m]", client.deleteWaits)
	}
}

func TestHelmActionNegativeTimeoutDisablesCumulativeDeadline(t *testing.T) {
	ac, _ := memoryActionConfig()
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	client := &hookWaitRecorder{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		watchDurations:     []time.Duration{8 * time.Minute, 8 * time.Minute},
	}
	ac.KubeClient = client

	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: -1,
	}

	if err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now); err != nil {
		t.Fatalf("negative ActionTimeout should disable deadline, got error: %v", err)
	}
	if !slices.Equal(client.waits, []time.Duration{0, 0}) {
		t.Fatalf("hook waits = %v, want [0 0]", client.waits)
	}
	client.deleteWaits = nil
	if err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: UNINSTALL}, nil, clock.Now); err != nil {
		t.Fatalf("negative ActionTimeout uninstall should disable deadline, got error: %v", err)
	}
	if !slices.Equal(client.deleteWaits, []time.Duration{0, 0}) {
		t.Fatalf("delete waits = %v, want [0 0]", client.deleteWaits)
	}
}

func TestHelmActionHookTimeoutRetryAndPendingRecovery(t *testing.T) {
	ac, store := memoryActionConfig()
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	client := &advancingErrClient{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
		advance:            time.Second,
		err:                context.DeadlineExceeded,
	}
	ac.KubeClient = client
	cfg := ApplyHelmChartConfig{Namespace: "default", ReleaseName: "example", ActionTimeout: time.Second}
	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
	}
	rel, err := store.Last(cfg.ReleaseName)
	if err != nil {
		t.Fatal(err)
	}
	if rel.Info.Status != release.StatusFailed {
		t.Fatalf("expected failed revision, got %v", rel.Info.Status)
	}
	plan, err := planInstallOrUpgrade(ac, cfg, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if plan.action != UPGRADE {
		t.Fatalf("expected upgrade after failed install, got %+v", plan)
	}
	client.err = nil
	client.advance = 0
	client.callIndex = 0
	if err := runHelmActionWithClock(ac, cfg, plan, chartWithTimeoutHooks(), clock.Now); err != nil {
		t.Fatal(err)
	}
	rel, err = store.Last(cfg.ReleaseName)
	if err != nil || rel.Info.Status != release.StatusDeployed {
		t.Fatalf("expected deployed revision after retry, got %+v (%v)", rel, err)
	}
}

func TestHelmActionTimeoutErrorIsValid(t *testing.T) {
	err := ErrHelmActionTimeout("example", "default", INSTALL, 5*time.Minute, context.DeadlineExceeded)
	if verr := meshkiterrors.ValidateCauses(meshkiterrors.GetCauses(err)); verr != nil {
		t.Fatalf("ErrHelmActionTimeout invalid causes: %v", verr)
	}
}

func TestDefaultPendingReleaseTimeoutExceedsDefaultActionTimeout(t *testing.T) {
	if DefaultPendingReleaseTimeout <= DefaultHelmActionTimeout {
		t.Fatalf("DefaultPendingReleaseTimeout (%s) must exceed DefaultHelmActionTimeout (%s)",
			DefaultPendingReleaseTimeout, DefaultHelmActionTimeout)
	}
}

func TestHelmActionUninstallTimeoutClassified(t *testing.T) {
	ac, store := memoryActionConfig()
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	client := &advancingErrClient{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
	}
	ac.KubeClient = client
	cfg := ApplyHelmChartConfig{Namespace: "default", ReleaseName: "example", ActionTimeout: time.Minute}
	// Install first so Helm renders and persists the release's Hooks slice.
	if err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now); err != nil {
		t.Fatalf("initial install failed: %v", err)
	}

	client.callIndex = 0
	client.advance = time.Minute
	client.err = context.DeadlineExceeded
	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: UNINSTALL}, nil, clock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
	}
	if !strings.Contains(meshkiterrors.GetLDescription(err), "uninstall") {
		t.Fatalf("long description %q should name uninstall", meshkiterrors.GetLDescription(err))
	}
	// Helm's execHook calls recordRelease while running the pre-delete hook after
	// Uninstall sets StatusUninstalling in memory, so a timed-out uninstall leaves
	// the release uninstalling (which pending-release recovery never auto-recovers).
	rel, storeErr := store.Last(cfg.ReleaseName)
	if storeErr != nil {
		t.Fatalf("store.Last: %v", storeErr)
	}
	if rel.Info.Status != release.StatusUninstalling {
		t.Fatalf("latest revision status = %v, want %v", rel.Info.Status, release.StatusUninstalling)
	}
}

func TestHelmActionUninstallDeleteAfterDeadline(t *testing.T) {
	ac, _ := memoryActionConfig()
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	base := &advancingDeleteClient{
		fullFakeKubeClient: &fullFakeKubeClient{
			hookWaitRecorder: &hookWaitRecorder{
				PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
				clock:              clock,
			},
		},
		clock:   clock,
		advance: 6 * time.Minute,
	}

	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: 5 * time.Minute,
	}
	ac.KubeClient = &hookWaitRecorder{
		PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		clock:              clock,
	}
	if err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks(), clock.Now); err != nil {
		t.Fatalf("initial install failed: %v", err)
	}
	ac.KubeClient = base
	err := runHelmActionWithClock(ac, cfg, helmReleasePlan{action: UNINSTALL}, nil, clock.Now)
	if got := meshkiterrors.GetCode(err); got != ErrHelmActionTimeoutCode {
		t.Fatalf("error code = %q (%v), want %q", got, err, ErrHelmActionTimeoutCode)
	}
	if base.deletes == 0 {
		t.Fatal("uninstall should call the delegated delete API")
	}
}

func TestHelmActionTimeoutThenPendingReleaseRecovery(t *testing.T) {
	// Simulate an install that left pending-install behind (e.g. process died mid-hook)
	// and verify recovery still works cleanly once past PendingReleaseTimeout with ActionTimeout set.
	ac, _ := memoryActionConfig()
	client := &hookWaitRecorder{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}}
	ac.KubeClient = client
	cfg := ApplyHelmChartConfig{
		Namespace:             "default",
		ReleaseName:           "example",
		Action:                INSTALL,
		UpgradeIfInstalled:    true,
		ActionTimeout:         5 * time.Minute,
		PendingReleaseTimeout: 10 * time.Minute,
		Logger:                func(string, ...interface{}) {},
	}
	now := time.Now()
	if err := ac.Releases.Create(&release.Release{
		Name: "example", Namespace: "default", Version: 1,
		Info:  &release.Info{Status: release.StatusPendingInstall},
		Chart: chartWithTimeoutHooks(),
	}); err != nil {
		t.Fatalf("seed pending release: %v", err)
	}
	plan, err := planInstallOrUpgrade(ac, cfg, now)
	if err != nil {
		t.Fatalf("planInstallOrUpgrade() error = %v", err)
	}
	if plan.abandoned == nil || !plan.replace {
		t.Fatalf("expected abandoned pending-install recovery with replace, got %+v", plan)
	}
	if err := recoverAbandonedRelease(ac, cfg, plan); err != nil {
		t.Fatalf("recoverAbandonedRelease() error = %v", err)
	}
	if err := runHelmAction(ac, cfg, plan, chartWithTimeoutHooks()); err != nil {
		t.Fatalf("recovery install failed: %v", err)
	}
	rel, err := ac.Releases.Last(cfg.ReleaseName)
	if err != nil || rel.Info.Status != release.StatusDeployed {
		t.Fatalf("latest release = %+v (%v), want deployed", rel, err)
	}
}

// zeroDeleteExpiryClient models Helm v3.19.4's WaitForDelete, which passes timeout directly to
// context.WithTimeout and therefore expires immediately when timeout == 0.
type zeroDeleteExpiryClient struct {
	*hookWaitRecorder
}

func (z *zeroDeleteExpiryClient) WaitForDelete(resources kube.ResourceList, timeout time.Duration) error {
	z.deleteWaits = append(z.deleteWaits, timeout)
	if timeout == 0 {
		return context.DeadlineExceeded
	}
	return z.hookWaitRecorder.WaitForDelete(resources, timeout)
}

func TestHelmActionNegativeTimeoutZeroWaitForDeleteExpiresImmediately(t *testing.T) {
	ac, _ := memoryActionConfig()
	client := &zeroDeleteExpiryClient{
		hookWaitRecorder: &hookWaitRecorder{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}},
	}
	ac.KubeClient = client
	cfg := ApplyHelmChartConfig{
		Namespace:     "default",
		ReleaseName:   "example",
		ActionTimeout: -1,
	}

	err := runHelmAction(ac, cfg, helmReleasePlan{action: INSTALL}, chartWithTimeoutHooks())
	if got := meshkiterrors.GetCode(err); got != ErrApplyHelmChartCode {
		t.Fatalf("error code = %q (%v), want %q (legacy zero-timeout error, not ActionTimeout)", got, err, ErrApplyHelmChartCode)
	}
	if !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
		t.Fatalf("error %q should carry context.DeadlineExceeded from zero-timeout WaitForDelete", err)
	}
	if len(client.deleteWaits) == 0 || client.deleteWaits[0] != 0 {
		t.Fatalf("deleteWaits = %v, want initial 0 timeout passed to WaitForDelete", client.deleteWaits)
	}
}

type partialKubeClient struct {
	kube.Interface
	ext kube.InterfaceExt
	twm kube.InterfaceThreeWayMerge
}

func (p *partialKubeClient) WaitForDelete(resources kube.ResourceList, timeout time.Duration) error {
	return p.ext.WaitForDelete(resources, timeout)
}

func (p *partialKubeClient) UpdateThreeWayMerge(orig, target kube.ResourceList, force bool) (*kube.Result, error) {
	return p.twm.UpdateThreeWayMerge(orig, target, force)
}

func TestWrapKubeClientOptionalInterfacesAllOrNothing(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)}
	budget := newDeadlineBudget(5*time.Minute, clock.Now)

	// Full client preserves all five optional interfaces.
	full := &fullFakeKubeClient{
		hookWaitRecorder: &hookWaitRecorder{PrintingKubeClient: &kubefake.PrintingKubeClient{Out: io.Discard}, clock: clock},
	}
	wrappedFull := wrapKubeClientWithDeadline(full, budget)
	if _, ok := wrappedFull.(kube.InterfaceExt); !ok {
		t.Fatal("full client wrapper lost InterfaceExt")
	}
	if _, ok := wrappedFull.(kube.InterfaceThreeWayMerge); !ok {
		t.Fatal("full client wrapper lost InterfaceThreeWayMerge")
	}
	if _, ok := wrappedFull.(kube.InterfaceLogs); !ok {
		t.Fatal("full client wrapper lost InterfaceLogs")
	}
	if _, ok := wrappedFull.(kube.InterfaceDeletionPropagation); !ok {
		t.Fatal("full client wrapper lost InterfaceDeletionPropagation")
	}
	if _, ok := wrappedFull.(kube.InterfaceResources); !ok {
		t.Fatal("full client wrapper lost InterfaceResources")
	}

	// Partial client omitting InterfaceLogs preserves InterfaceExt only (documented all-or-nothing behavior).
	partial := &partialKubeClient{Interface: full, ext: full, twm: full}
	wrappedPartial := wrapKubeClientWithDeadline(partial, budget)
	if _, ok := wrappedPartial.(kube.InterfaceExt); !ok {
		t.Fatal("partial client wrapper should preserve InterfaceExt")
	}
	if _, ok := wrappedPartial.(kube.InterfaceThreeWayMerge); ok {
		t.Fatal("partial client wrapper unexpectedly advertised InterfaceThreeWayMerge without all optional interfaces")
	}
}

func TestHelmActionTimeoutErrorCoversHookAndResourceCauses(t *testing.T) {
	err := ErrHelmActionTimeout("example", "default", UNINSTALL, 5*time.Minute, context.DeadlineExceeded)
	causes := meshkiterrors.GetCauses(err)
	if verr := meshkiterrors.ValidateCauses(causes); verr != nil {
		t.Fatalf("invalid causes: %v", verr)
	}
	var ids []string
	for _, c := range causes {
		ids = append(ids, c.ID)
	}
	for _, want := range []string{"hook-wait-exceeded-timeout", "hook-workload-stuck", "resource-operation-exceeded-timeout"} {
		if !slices.Contains(ids, want) {
			t.Fatalf("causes %v missing expected id %q", ids, want)
		}
	}
}
