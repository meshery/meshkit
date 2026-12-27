package kubernetes

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/meshery/meshkit/utils"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/getter"
	"helm.sh/helm/v3/pkg/kube"
	"helm.sh/helm/v3/pkg/repo"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

// HelmDriver is the type for helm drivers
type HelmDriver string

// HelmChartAction is the type for helm chart actions
type HelmChartAction int64

const (
	// ConfigMap HelmDriver can be used to instruct
	// helm to use configmaps as backend
	ConfigMap HelmDriver = "configmap"

	// Secret HelmDriver can be used to instruct
	// helm to use secrets as backend
	Secret HelmDriver = "secret"

	// SQL HelmDriver can be used to instruct
	// helm to use sql as backend
	//
	// This should be used when release information
	// is expected to be greater than 1MB
	SQL HelmDriver = "sql"
)

const (
	INSTALL HelmChartAction = iota
	UPGRADE
	UNINSTALL
)

const (
	// Stable is the default repository for helm v3
	Stable = "https://charts.helm.sh/stable"

	// Latest is the default version for helm charts
	Latest = ">0.0.0-0"

	helmDriverSQLConnectionStringEnv = "HELM_DRIVER_SQL_CONNECTION_STRING"
)

var (
	// downloadLocaton is the location where downloaded helm charts
	// will be stored. os.TempDir will ensure that the path is cross
	// platform
	downloadLocation = os.TempDir()
	// Helm's SQL driver accepts its connection string only through the process
	// environment. Serialize the set/init/restore sequence to prevent concurrent
	// Helm initializations from reading one another's connection strings.
	helmDriverEnvMu sync.Mutex
)

// HelmIndex holds the index.yaml data in the struct format
type HelmIndex struct {
	APIVersion string      `yaml:"apiVersion"`
	Entries    HelmEntries `yaml:"entries"`
}

// HelmEntries holds the data for all of the entries present
// in the helm repository
type HelmEntries map[string][]HelmEntryMetadata

// HelmEntryMetadata is the struct for holding the metadata
// associated with a helm repositories' entry
type HelmEntryMetadata struct {
	APIVersion string `yaml:"apiVersion"`
	AppVersion string `yaml:"appVersion"`
	Name       string `yaml:"name"`
	Version    string `yaml:"version"`
}

// HelmChartLocation describes the structure for defining
// the location for helm chart
type HelmChartLocation struct {
	// Repository is the url of the helm repository
	//
	// Defaults to https://charts.helm.sh/stable
	Repository string

	// Chart is the name of the chart that is supposed
	// to be installed. This chart must me present in the
	// https://REPOSITORY/index.yaml
	Chart string

	// Version is the chart version. This version
	// must be present in the https://REPOSITORY/index.yaml
	//
	// Defaults to Latest
	Version string

	// AppVersion unlike the Version is the actual version of the
	// application. This app version must be present in the
	// https://REPOSITORY/index.yaml
	//
	// If this is defined then chart version will be ignored
	AppVersion string
}

// ApplyHelmChartConfig defines the options that ApplyHelmChart
// can take
type ApplyHelmChartConfig struct {
	// ChartLocation is the remote location of the helm chart
	//
	// Either ChartLocation or URL can be defined, if both of them
	// are defined then URL is given the preferenece
	ChartLocation HelmChartLocation

	// ReleaseName for deploying charts
	ReleaseName string

	// SkipCRDs while installation
	SkipCRDs bool

	// Kubernetes version against which the DryRun is performed
	KubernetesVersion string

	// UpgradeIfInstalled makes an INSTALL idempotent: the latest revision of the release decides
	// whether it is installed or upgraded, the way helm upgrade --install does, and a release that
	// an interrupted operation left pending is recovered rather than failing every later call.
	//
	//   - not installed: install.
	//   - deployed, failed or superseded: upgrade.
	//   - uninstalled with its history kept: install, replacing the uninstalled release.
	//   - pending-install, pending-upgrade or pending-rollback for less than
	//     PendingReleaseTimeout: ErrHelmReleasePending, since the operation may still be running.
	//   - pending for longer: the revision is marked failed and the release is upgraded, or
	//     installed again when no revision of it was ever deployed.
	//   - uninstalling: ErrHelmReleaseState; finishing the uninstall is left to an operator.
	//
	// It has no effect on any other Action.
	UpgradeIfInstalled bool

	// ActionTimeout sets both the explicit Helm SDK action timeout and the overall deadline
	// across all sequential hook and resource waits for install, upgrade and uninstall.
	//
	// Zero selects DefaultHelmActionTimeout (5m), sized below DefaultPendingReleaseTimeout (10m)
	// so normal wait-bounded operations finish before pending-release recovery triggers. Because
	// Helm iterates over Create/Update resources sequentially without a context, very large charts
	// with slow API calls can still exceed PendingReleaseTimeout. A positive value sets a custom
	// deadline; raise PendingReleaseTimeout alongside it when automatic pending-release recovery
	// is enabled. A negative value disables the overall deadline and restores Helm's legacy zero
	// SDK timeout (WatchUntilReady waits indefinitely, while WaitForDelete expires immediately in
	// Helm v3.19.4). For long-running hooks that rely on delete waits, pass a large positive
	// ActionTimeout and raise PendingReleaseTimeout alongside it.
	ActionTimeout time.Duration

	// PendingReleaseTimeout is how long the latest revision of a release may stay
	// pending-install, pending-upgrade or pending-rollback before an INSTALL with
	// UpgradeIfInstalled treats the operation that left it there as abandoned, marks the
	// revision failed and upgrades (or, if never deployed, reinstalls) the release.
	//
	// Helm records no owner or heartbeat for an operation, so elapsed time is the only sign that
	// one was abandoned. Raise it when the total duration of a deployment can exceed it;
	// a negative value turns the recovery off, so a pending release is always reported
	// as ErrHelmReleasePending.
	//
	// Defaults to DefaultPendingReleaseTimeout.
	PendingReleaseTimeout time.Duration

	// MaxHistory is the number of revisions an UPGRADE keeps for the release; older ones are
	// deleted. A negative value keeps every revision.
	//
	// Defaults to DefaultHelmMaxHistory.
	MaxHistory int

	// URL is the url for charts
	//
	// Either ChartLocation or URL can be defined, if both of them
	// are defined then URL is given the preferenece
	URL string

	// LocalPath is the local path where the routine can find the helm chart
	//
	// If this is provided then both URL and ChartLocation will be completely
	// ignored
	LocalPath string

	// HelmDriver is used to determine the backend
	// information used by helm for managing release
	//
	// Defaults to Secret
	HelmDriver HelmDriver

	// SQLConnectionString is the connection uri
	// for the postgresql database which will be used if
	// the HelmDriver is set to SQL
	SQLConnectionString string

	// Namespace in which the resources are supposed to
	// be deployed
	//
	// Defaults to "default"
	Namespace string

	// CreateNamespace creates namespace if it doesn't exist
	//
	// Defaults to false
	CreateNamespace bool

	// OverrideValues are used during installation
	// to override the values present in Values.yaml
	// it is equivalent to --set or --set-file helm flag
	OverrideValues map[string]interface{}

	// Action indicates if the requested action is UNINSTALL, UPGRADE or INSTALL
	//
	// If this is not provided, it performs an INSTALL operation
	Action HelmChartAction

	// Logger that will be used by the client to print the logs
	//
	// If nothing is provided then a dummy logger is used
	Logger func(string, ...interface{})

	// DryRun will skip actual run, useful for testing
	DryRun bool

	// DownloadLocation defines the location where the user wants to download the helm charts
	// If this is not provided, the helm chart is downloaded to the "/tmp" folder
	DownloadLocation string
}

// ApplyHelmChart takes in the url for the helm chart
// and applies that chart as per the ApplyHelmChartOptions
//
// The Helm library requires the environment variable KUBECONFIG to be set.
//
// ApplyHelmChart supports:
//
// - Installation and uninstallation of charts.
//
// - All storage drivers.
//
// - Chart location as a url as well as in form of repository (url) and chart name.
//
// - Override values (equivalent to --set, --set-file, --values in helm).
//
// Examples:
//
// Install Traefik Mesh using URL:
//
//	err = client.ApplyHelmChart(k8s.ApplyHelmChartConfig{
//	        Namespace:       "traefik-mesh",
//	        CreateNamespace: true,
//	        URL:             "https://helm.traefik.io/mesh/traefik-mesh-3.0.6.tgz",
//	})
//
// Install Traefik Mesh using repository:
//
//	err = cl.ApplyHelmChart(k8s.ApplyHelmChartConfig{
//	        ChartLocation: k8s.HelmChartLocation{
//	            Repository: "https://helm.traefik.io/mesh",
//	            Chart:      "traefik-mesh",
//	        },
//	        Namespace:       "traefik-mesh",
//	        CreateNamespace: true,
//	})
//
// Install Consul Service Mesh overriding values using a values file (equivalent to -f/--values in helm):
//
//	p := getter.All(cli.New())
//	valueOpts := &values.Options{}
//	if valuesFile, ok := operation.AdditionalProperties[config.HelmChartValuesFileKey]; ok {
//		valueOpts.ValueFiles = []string{path.Join("consul", "config_templates", valuesFile)}
//	}
//	vals, err := valueOpts.MergeValues(p)
//
//	err = kubeClient.ApplyHelmChart(mesherykube.ApplyHelmChartConfig{
//		Namespace:       request.Namespace,
//		CreateNamespace: true,
//		Delete:          request.IsDeleteOperation,
//		ChartLocation: mesherykube.HelmChartLocation{
//			Repository: operation.AdditionalProperties[config.HelmChartRepositoryKey],
//			Chart:      operation.AdditionalProperties[config.HelmChartChartKey],
//			Version:    operation.AdditionalProperties[config.HelmChartVersionKey],
//		},
//		OverrideValues: vals,
//	})
//
// Errors name what failed, so that callers can report a cause and remedy that fit:
// ErrHelmChartFetch (the chart could not be located, downloaded or loaded),
// ErrHelmClusterUnreachable (the API server could not be reached), ErrHelmReleaseStorage (the
// release record could not be read or written), ErrHelmReleasePending and ErrHelmReleaseState
// (the release is in a state that blocks the install, see UpgradeIfInstalled),
// ErrHelmActionTimeout (the operation exceeded ActionTimeout), and ErrApplyHelmChart (Helm's
// install, upgrade or uninstall itself failed).
//
// Calls for the same release in the same cluster and namespace are serialized within the
// process. Across processes, Helm's release record is the only protection, which is what
// PendingReleaseTimeout accounts for.
func (c *Client) ApplyHelmChart(cfg ApplyHelmChartConfig) error {
	setupDefaults(&cfg)

	// An uninstall needs only the release name, so when the name is given it does not depend on
	// the chart repository being reachable.
	var helmChart *chart.Chart
	if cfg.Action != UNINSTALL || cfg.ReleaseName == "" {
		var err error
		if helmChart, err = c.fetchChart(&cfg); err != nil {
			return ErrHelmChartFetch(err)
		}
		if cfg.ReleaseName == "" {
			cfg.ReleaseName = helmChart.Name()
		}
		if err = checkIfInstallable(helmChart); err != nil {
			return err
		}
	}

	unlock := lockHelmRelease(c, cfg.Namespace, cfg.ReleaseName)
	defer unlock()

	actionConfig, err := newHelmActionConfig(c, cfg, c.getRESTClientGetter())
	if err != nil {
		return ErrHelmReleaseStorage(cfg.ReleaseName, cfg.Namespace, err)
	}
	// Every Helm action checks this first too, but reports it as an ordinary action failure.
	if err = actionConfig.KubeClient.IsReachable(); err != nil {
		return ErrHelmClusterUnreachable(cfg.ReleaseName, cfg.Namespace, err)
	}

	plan := helmReleasePlan{action: cfg.Action}
	if cfg.Action == INSTALL && cfg.UpgradeIfInstalled {
		if plan, err = planInstallOrUpgrade(actionConfig, cfg, time.Now()); err != nil {
			return err
		}
		if err = recoverAbandonedRelease(actionConfig, cfg, plan); err != nil {
			return err
		}
	}

	return runHelmAction(actionConfig, cfg, plan, helmChart)
}

// setupDefaults adds the default value to the configuration
func setupDefaults(cfg *ApplyHelmChartConfig) {
	if cfg.URL == "" {
		if cfg.ChartLocation.Repository == "" {
			cfg.ChartLocation.Repository = Stable
		}
		if cfg.ChartLocation.Version == "" {
			cfg.ChartLocation.Version = Latest
		}
	}
	if cfg.HelmDriver == "" {
		cfg.HelmDriver = Secret
	}
	if cfg.Namespace == "" {
		cfg.Namespace = "default"
	}
	if cfg.Logger == nil {
		cfg.Logger = func(string, ...interface{}) {} // Dummy logger for helm packages
	}
}

// setupChartVersion takes in the configuration and assigns a chart version
// if an app version is provided. If app version is not provided then it will
// skip any processing
func setupChartVersion(cfg *ApplyHelmChartConfig) error {
	if cfg.ChartLocation.AppVersion != "" {
		var err error
		cfg.ChartLocation.Version, err = HelmConvertAppVersionToChartVersion(
			cfg.ChartLocation.Repository,
			cfg.ChartLocation.Chart,
			cfg.ChartLocation.AppVersion,
		)

		return err
	}

	return nil
}

// getHelmLocalPath takes in the configuration and returns path to helm chart
// on the local file system
//
// If cfg has LocalPath defined then it will skip downloading and assumes that
// the chart exists at the mentioned location
func getHelmLocalPath(cfg ApplyHelmChartConfig) (string, error) {
	if cfg.LocalPath != "" {
		return cfg.LocalPath, nil
	}

	url, err := getHelmChartURL(cfg)
	if err != nil {
		return "", err
	}

	return fetchHelmChart(url, cfg.DownloadLocation)
}

// getHelmChartURL returns the chart url irrespective of the chosen method for
// performing action
func getHelmChartURL(cfg ApplyHelmChartConfig) (string, error) {
	if cfg.URL == "" {
		return createHelmPathFromHelmChartLocation(cfg.ChartLocation)
	}

	return cfg.URL, nil
}

// fetchHelmChart downloads the charts from the given url and returns
// the location of the downloaded chart
//
// if the chart is already present in the download location
// then the download is skipped
//
// Because an existing file is reused as is, the chart is downloaded into a temporary file next to
// it and renamed into place only once complete. Writing the final path directly would let a
// failed or interrupted download leave a truncated chart there, which every later call would
// then reuse and fail to load.
func fetchHelmChart(chartURL, downloadPath string) (string, error) {
	filename := filepath.Base(chartURL)

	// This allows the caller of the function to use the perfered location to download the helm chart, e.g. "~/.meshery/manifests"
	if downloadPath == "" {
		downloadPath = filepath.Join(downloadLocation, filename)
	} else {
		downloadPath = filepath.Join(downloadPath, filename)
	}

	// Skip the download if chart already exists
	if _, err := os.Stat(downloadPath); err == nil {
		return downloadPath, nil
	}

	// Download into a temporary directory beside the target, not a temporary
	// file: os.CreateTemp makes its file owner-only (0600) whatever the umask,
	// while the file DownloadFile creates in the directory gets the mode a
	// direct download to the final path would have (0666 before the umask),
	// so a chart cached by one user stays loadable by another exactly when
	// the umask allows it. The rename stays on one filesystem, so it is atomic.
	tmpDir, err := os.MkdirTemp(filepath.Dir(downloadPath), "."+filename+".*.part")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tmpPath := filepath.Join(tmpDir, filename)
	if err = utils.DownloadFile(tmpPath, chartURL); err != nil {
		return "", err
	}
	if err = os.Rename(tmpPath, downloadPath); err != nil {
		return "", err
	}

	return downloadPath, nil
}

// checkIfInstallable validates if a chart can be installed
//
// Application chart type is only installable
func checkIfInstallable(ch *chart.Chart) error {
	switch ch.Metadata.Type {
	case "", "application":
		return nil
	}
	return ErrApplyHelmChart(fmt.Errorf("%s charts are not installable", ch.Metadata.Type))
}

// createHelmActionConfig initializes and returns a Helm action.Configuration
// using restClientGetter to resolve Kubernetes credentials - this is what
// allows exec-based credential plugins (e.g. `aws eks get-token`) to keep
// working with Helm, since restClientGetter is queried afresh rather than
// baking a single, static rest.Config into the configuration. When
// cfg.HelmDriver is SQL and a connection string is supplied, the connection
// string is exposed via the process environment only for the duration of
// initialization, through withHelmSQLConnectionString.
var newHelmActionConfig = (*Client).createHelmActionConfig

func setKubeClientNamespace(actionConfig *action.Configuration, namespace string) {
	if actionConfig == nil || namespace == "" {
		return
	}
	if kc, ok := actionConfig.KubeClient.(*kube.Client); ok {
		kc.Namespace = namespace
	}
}

func (c *Client) createHelmActionConfig(cfg ApplyHelmChartConfig, restClientGetter genericclioptions.RESTClientGetter) (*action.Configuration, error) {
	actionConfig := new(action.Configuration)
	initialize := func() error {
		return actionConfig.Init(restClientGetter, cfg.Namespace, string(cfg.HelmDriver), cfg.Logger)
	}

	var err error
	if cfg.HelmDriver == SQL && cfg.SQLConnectionString != "" {
		err = withHelmSQLConnectionString(cfg.SQLConnectionString, initialize)
	} else {
		err = initialize()
	}
	if err != nil {
		return nil, err
	}

	setKubeClientNamespace(actionConfig, cfg.Namespace)

	return actionConfig, nil
}

// withHelmSQLConnectionString exposes the SQL connection string only while
// Helm initializes its SQL storage driver, then restores the previous process
// environment. Helm does not provide a direct configuration parameter for it.
func withHelmSQLConnectionString(connectionString string, initialize func() error) (err error) {
	helmDriverEnvMu.Lock()
	defer helmDriverEnvMu.Unlock()

	previousValue, wasSet := os.LookupEnv(helmDriverSQLConnectionStringEnv)
	if err = os.Setenv(helmDriverSQLConnectionStringEnv, connectionString); err != nil {
		return err
	}
	defer func() {
		var restoreErr error
		if wasSet {
			restoreErr = os.Setenv(helmDriverSQLConnectionStringEnv, previousValue)
		} else {
			restoreErr = os.Unsetenv(helmDriverSQLConnectionStringEnv)
		}
		if err == nil {
			err = restoreErr
		}
	}()

	return initialize()
}

// runHelmAction runs the Helm action the plan names against the release cfg.ReleaseName, and
// reports timeouts as ErrHelmActionTimeout and other failures as ErrApplyHelmChart. ch is the
// loaded chart, unused (and possibly nil) for an uninstall.
func runHelmAction(actionConfig *action.Configuration, cfg ApplyHelmChartConfig, plan helmReleasePlan, ch *chart.Chart) error {
	return runHelmActionWithClock(actionConfig, cfg, plan, ch, time.Now)
}

func runHelmActionWithClock(actionConfig *action.Configuration, cfg ApplyHelmChartConfig, plan helmReleasePlan, ch *chart.Chart, now func() time.Time) error {
	timeout := helmActionTimeout(cfg)
	var budget *deadlineBudget
	if timeout > 0 {
		budget = newDeadlineBudget(timeout, now)
		origKubeClient := actionConfig.KubeClient
		actionConfig.KubeClient = wrapKubeClientWithDeadline(origKubeClient, budget)
		defer func() {
			actionConfig.KubeClient = origKubeClient
		}()
	}

	var err error
	switch plan.action {
	case UNINSTALL:
		act := action.NewUninstall(actionConfig)
		act.Timeout = timeout
		act.DryRun = cfg.DryRun
		_, err = act.Run(cfg.ReleaseName)
	case UPGRADE:
		act := action.NewUpgrade(actionConfig)
		act.Timeout = timeout
		act.Namespace = cfg.Namespace
		act.DryRun = cfg.DryRun
		act.MaxHistory = helmMaxHistory(cfg)
		// The release, not the chart: the two names differ whenever ReleaseName is set.
		_, err = act.Run(cfg.ReleaseName, ch, cfg.OverrideValues)
	default:
		act := action.NewInstall(actionConfig)
		act.Timeout = timeout
		act.ReleaseName = cfg.ReleaseName
		act.CreateNamespace = cfg.CreateNamespace
		act.Namespace = cfg.Namespace
		act.DryRun = cfg.DryRun
		act.Replace = plan.replace
		_, err = act.Run(ch, cfg.OverrideValues)
	}
	if err != nil {
		if budget != nil && budget.isExpired() {
			return ErrHelmActionTimeout(cfg.ReleaseName, cfg.Namespace, plan.action, timeout, err)
		}
		return ErrApplyHelmChart(err)
	}
	// Do not turn a nil return from act.Run into ErrHelmActionTimeout: Helm has already persisted
	// StatusDeployed or StatusUninstalled, and returning an error would contradict release state.
	return nil
}

// createHelmPathFromHelmChartLocation takes in the HelmChartLocation and returns the
// chart url which can be used to download the chart
func createHelmPathFromHelmChartLocation(loc HelmChartLocation) (string, error) {
	if loc.Chart == "" {
		return "", fmt.Errorf("\"Chart\" cannot be empty")
	}

	chartURL, err := repo.FindChartInRepoURL(loc.Repository, loc.Chart, loc.Version, "", "", "", getter.Providers{
		getter.Provider{
			Schemes: []string{"http", "https"},
			New:     getter.NewHTTPGetter,
		},
	},
	)
	if err != nil {
		return "", err
	}

	return chartURL, nil
}

// HelmConvertAppVersionToChartVersion takes in the repo, chart and app version and
// returns the corresponding chart version for the same
func HelmConvertAppVersionToChartVersion(repo, chart, appVersion string) (string, error) {
	return HelmAppVersionToChartVersion(repo, chart, normalizeVersion(appVersion))
}

// HelmChartVersionToAppVersion takes in the repo, chart and chart version and
// returns the corresponding app version for the same without normalizing the app version
func HelmChartVersionToAppVersion(repo, chart, chartVersion string) (string, error) {
	helmIndex, err := createHelmIndex(repo)
	if err != nil {
		return "", ErrCreatingHelmIndex(err)
	}

	entryMetadata, exists := helmIndex.Entries.GetEntryWithChartVersion(chart, chartVersion)
	if !exists {
		return "", ErrEntryWithChartVersionNotExists(chart, chartVersion)
	}

	return entryMetadata.AppVersion, nil
}

// HelmAppVersionToChartVersion takes in the repo, chart and app version and
// returns the corresponding chart version for the same without normalizing the app version
func HelmAppVersionToChartVersion(repo, chart, appVersion string) (string, error) {
	helmIndex, err := createHelmIndex(repo)
	if err != nil {
		return "", ErrCreatingHelmIndex(err)
	}

	entryMetadata, exists := helmIndex.Entries.GetEntryWithAppVersion(chart, appVersion)
	if !exists {
		return "", ErrEntryWithAppVersionNotExists(chart, appVersion)
	}

	return entryMetadata.Version, nil
}

// createHelmIndex takes in the repo name and creates a
// helm index for it. Helm index is basically marshaled version of
// index.yaml file present in the remote helm repository
func createHelmIndex(repo string) (*HelmIndex, error) {
	url := fmt.Sprintf("%s/index.yaml", repo)

	// helm repository path will alaways be variable hence,
	// #nosec
	resp, err := http.Get(url)
	if err != nil {
		return nil, ErrHelmRepositoryNotFound(repo, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrHelmRepositoryNotFound(repo, fmt.Errorf("unexpected status %d from %s", resp.StatusCode, url))
	}

	var hi HelmIndex
	dec := yaml.NewDecoder(resp.Body)
	if err := dec.Decode(&hi); err != nil {
		return nil, utils.ErrDecodeYaml(err)
	}

	return &hi, nil
}

// GetEntryWithAppVersion takes in the entry name and the appversion and returns the corresponding
// metadata for the parameters if it exists
func (helmEntries HelmEntries) GetEntryWithAppVersion(entry, appVersion string) (HelmEntryMetadata, bool) {
	hem, ok := helmEntries[entry]
	if !ok {
		return HelmEntryMetadata{}, false
	}

	for _, v := range hem {
		if v.Name == entry && v.AppVersion == appVersion {
			return v, true
		}
	}

	return HelmEntryMetadata{}, false
}

// GetEntryWithChartVersion takes in the entry name and the chart version and returns the corresponding
// metadata for the parameters if it exists
func (helmEntries HelmEntries) GetEntryWithChartVersion(entry, chartVersion string) (HelmEntryMetadata, bool) {
	hem, ok := helmEntries[entry]
	if !ok {
		return HelmEntryMetadata{}, false
	}

	for _, v := range hem {
		if v.Name == entry && v.Version == chartVersion {
			return v, true
		}
	}

	return HelmEntryMetadata{}, false
}

// normalizeVerion takes in a version and adds "v" prefix
// if it isn't already present
func normalizeVersion(version string) string {
	if strings.HasPrefix(version, "v") {
		return version
	}

	return fmt.Sprintf("v%s", version)
}
