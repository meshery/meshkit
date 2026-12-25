package kubernetes

import (
	"sync"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
)

// requireRevisions fails unless the release has exactly revisions 1..want.
func requireRevisions(t *testing.T, s *storage.Storage, name string, want int) {
	t.Helper()
	for v := 1; v <= want; v++ {
		if _, err := s.Get(name, v); err != nil {
			t.Fatalf("revision %d of %q is missing: %v", v, name, err)
		}
	}
	if _, err := s.Get(name, want+1); err == nil {
		t.Fatalf("revision %d of %q exists, want only %d revisions", want+1, name, want)
	}
}

// upgradeConcurrently starts one UpgradeHelmChartOnce per config at the same moment and returns
// the outcomes and errors in the same order.
func upgradeConcurrently(c *Client, cfgs []ApplyHelmChartConfig) ([]HelmUpgradeOutcome, []error) {
	outcomes := make([]HelmUpgradeOutcome, len(cfgs))
	errs := make([]error, len(cfgs))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range cfgs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			outcomes[i], errs[i] = c.UpgradeHelmChartOnce(cfgs[i])
		}(i)
	}
	close(start)
	wg.Wait()
	return outcomes, errs
}

// The bug in meshery/meshkit#1334: the server upgrades a model's dependent chart once per
// component, at the same time. Those calls must add one revision between them and all succeed,
// where ApplyHelmChart fails all but one with "release: already exists".
func TestUpgradeHelmChartOnceConcurrentCallsUpgradeOnce(t *testing.T) {
	// The slow download keeps the first call busy until every caller has started, so all of them
	// overlap the one upgrade.
	s, cfg, _ := chartFixture(t, 100*time.Millisecond)
	storeReleaseWithChart(t, s, "testchart", "0.1.0")

	const callers = 8
	cfgs := make([]ApplyHelmChartConfig, callers)
	for i := range cfgs {
		cfgs[i] = cfg
	}
	outcomes, errs := upgradeConcurrently(&Client{}, cfgs)

	upgraded := 0
	for i := range outcomes {
		if errs[i] != nil {
			t.Fatalf("caller %d: unexpected error %v", i, errs[i])
		}
		switch outcomes[i] {
		case HelmUpgraded:
			upgraded++
		case HelmUpgradedByOverlappingCall:
		default:
			t.Fatalf("caller %d: outcome %v", i, outcomes[i])
		}
	}
	if upgraded != 1 {
		t.Fatalf("callers that upgraded = %d, want 1", upgraded)
	}
	requireRevisions(t, s, "testchart", 2)
}

// An upgrade asked for after another has finished is a new request and must run.
func TestUpgradeHelmChartOnceUpgradesAgainLater(t *testing.T) {
	s, cfg, _ := onceFixture(t)
	storeReleaseWithChart(t, s, "testchart", "0.1.0")
	client := &Client{}

	for want := 2; want <= 3; want++ {
		outcome, err := client.UpgradeHelmChartOnce(cfg)
		if err != nil || outcome != HelmUpgraded {
			t.Fatalf("upgrade to revision %d = %v, %v, want HelmUpgraded, nil", want, outcome, err)
		}
		requireRevisions(t, s, "testchart", want)
	}
}

// Without a release there is nothing to upgrade, so the chart is installed, as ApplyHelmChart does
// with UpgradeIfInstalled. Concurrent callers still install it once.
func TestUpgradeHelmChartOnceInstallsAMissingRelease(t *testing.T) {
	s, cfg, _ := chartFixture(t, 100*time.Millisecond)

	outcomes, errs := upgradeConcurrently(&Client{}, []ApplyHelmChartConfig{cfg, cfg, cfg})
	for i := range outcomes {
		if errs[i] != nil {
			t.Fatalf("caller %d: unexpected error %v", i, errs[i])
		}
	}
	requireRevisions(t, s, "testchart", 1)
	rel, err := s.Get("testchart", 1)
	if err != nil || rel.Info.Status != release.StatusDeployed {
		t.Fatalf("release = %v, %v, want a deployed release", rel, err)
	}
}

// Only a successful upgrade is shared: a waiting call must try for itself, and report its own
// failure, rather than report success for an upgrade that did not happen.
func TestUpgradeHelmChartOnceDoesNotShareAFailure(t *testing.T) {
	s, cfg, _ := chartFixture(t, 100*time.Millisecond)
	// Helm refuses to upgrade a release that has an operation in progress.
	storeRelease(t, s, "testchart", release.StatusPendingUpgrade)

	_, errs := upgradeConcurrently(&Client{}, []ApplyHelmChartConfig{cfg, cfg, cfg})
	for i, err := range errs {
		if err == nil {
			t.Fatalf("caller %d: no error, want each caller to report the failed upgrade", i)
		}
	}
	requireRevisions(t, s, "testchart", 1)
}

// Calls that ask for different values want different releases, so neither may stand in for the
// other.
func TestUpgradeHelmChartOnceDoesNotShareOtherValues(t *testing.T) {
	s, cfg, _ := chartFixture(t, 100*time.Millisecond)
	storeReleaseWithChart(t, s, "testchart", "0.1.0")
	a, b := cfg, cfg
	a.OverrideValues = map[string]interface{}{"replicas": 1}
	b.OverrideValues = map[string]interface{}{"replicas": 2}

	outcomes, errs := upgradeConcurrently(&Client{}, []ApplyHelmChartConfig{a, b})
	for i := range outcomes {
		if errs[i] != nil || outcomes[i] != HelmUpgraded {
			t.Fatalf("caller %d = %v, %v, want HelmUpgraded, nil", i, outcomes[i], errs[i])
		}
	}
	requireRevisions(t, s, "testchart", 3)
}

// The records of past upgrades must not outlive the calls that can use them, and the locks must
// all be released.
func TestUpgradeHelmChartOnceLeavesNothingBehind(t *testing.T) {
	s, cfg, _ := onceFixture(t)
	storeReleaseWithChart(t, s, "testchart", "0.1.0")
	before := helmLockCount()

	if _, errs := upgradeConcurrently(&Client{}, []ApplyHelmChartConfig{cfg, cfg, cfg}); errs[0] != nil {
		t.Fatalf("unexpected error %v", errs[0])
	}
	if got := helmLockCount(); got != before {
		t.Fatalf("lock table has %d entries after the upgrades, want %d", got, before)
	}
	helmUpgradesMu.Lock()
	records, inFlight := len(helmUpgrades), helmUpgradesInFlight
	helmUpgradesMu.Unlock()
	if records != 0 || inFlight != 0 {
		t.Fatalf("after the upgrades: %d upgrade records, %d calls in flight, want 0 and 0", records, inFlight)
	}
}

// The upgrade action must act on the configured release name. It used the chart's name, so a
// release installed under another name could not be upgraded.
func TestApplyHelmChartUpgradesTheNamedRelease(t *testing.T) {
	s, cfg, _ := onceFixture(t)
	cfg.ReleaseName = "operator"
	client := &Client{}

	if err := client.ApplyHelmChart(cfg); err != nil {
		t.Fatalf("install: %v", err)
	}
	cfg.UpgradeIfInstalled = true
	if err := client.ApplyHelmChart(cfg); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	requireRevisions(t, s, "operator", 2)
	if _, err := s.Get("testchart", 1); err == nil {
		t.Fatal("a release named after the chart was created")
	}
}
