package kubernetes

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/meshery/meshkit/utils"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// DetectKubeConfig detects the kubeconfig for the kubernetes cluster and returns it.
// It delegates to detectKubeConfig, discarding the clientcmd.ClientConfig loader;
// use detectKubeConfig directly when the loader must be retained (e.g. to keep
// exec-based credential plugins working across requests).
//
// When the kubeconfig user's exec stanza is a recognized cloud credential
// plugin (EKS or GKE) and the cluster endpoint belongs to that cloud, the
// returned config mints bearer tokens in process instead of forking the
// plugin; see package cloudauth. A GKE IP endpoint is accepted only after
// the GKE API confirms the IP and CA. The current context and cluster names
// are passed as the lookup hint. Credential setup runs here, so when
// in-process minting cannot be used (no cloud credentials, or an endpoint
// the process's credentials may not be sent to) and the plugin binary is
// not on PATH either, DetectKubeConfig fails at load time with
// cloudauth.ErrInProcessCloudAuthUnavailable or
// cloudauth.ErrUntrustedClusterEndpoint, instead of returning a config whose
// first request would fail to run the missing plugin.
func DetectKubeConfig(configfile []byte) (config *rest.Config, err error) {
	var loader clientcmd.ClientConfig
	config, loader, err = detectKubeConfig(configfile)
	if err != nil {
		return nil, err
	}
	if err := applyCloudAuth(newRESTConfigAuthenticator(), loader, config); err != nil {
		return nil, err
	}
	return config, nil
}

// detectKubeConfig is the implementation behind DetectKubeConfig. In addition
// to the resolved *rest.Config, it also returns the clientcmd.ClientConfig
// loader that produced it, when one was used (i.e. for every source except
// an in-cluster config). Callers that only need the rest.Config should use
// DetectKubeConfig; callers that need to preserve authentication mechanisms
// which must be re-resolved per request - such as exec-based credential
// plugins - should retain the loader as well.
func detectKubeConfig(configfile []byte) (config *rest.Config, loader clientcmd.ClientConfig, err error) {
	if len(configfile) > 0 {
		var cfgFile []byte

		_, cfgFile, err = ProcessConfig(configfile, "")
		if err != nil {
			return nil, nil, err
		}

		config, loader, err = loadClientConfigFromKubeconfig(cfgFile)
		if err != nil {
			return nil, nil, ErrRestConfigFromKubeConfig(err)
		}
		return config, loader, nil
	}

	// If deployed within the cluster
	if config, err = rest.InClusterConfig(); err == nil {
		return config, nil, nil
	}

	// Look for kubeconfig from the path mentioned in $KUBECONFIG
	kubeconfig := os.Getenv("KUBECONFIG")
	if kubeconfig != "" {
		// KUBECONFIG expresses an explicit target. Fail closed instead of falling
		// back to the default file, which could target another cluster.
		var cfgFile []byte
		_, cfgFile, err = ProcessConfig(kubeconfig, "")
		if err != nil {
			return nil, nil, err
		}
		config, loader, err = loadClientConfigFromKubeconfig(cfgFile)
		if err != nil {
			return nil, nil, ErrRestConfigFromKubeConfig(err)
		}
		return config, loader, nil
	}

	// Look for kubeconfig at the default path
	path := filepath.Join(utils.GetHome(), ".kube", "config")
	var cfgFile []byte
	_, cfgFile, err = ProcessConfig(path, "")
	if err != nil {
		return nil, nil, err
	}
	if config, loader, err = loadClientConfigFromKubeconfig(cfgFile); err == nil {
		return config, loader, nil
	}

	return nil, nil, ErrRestConfigFromKubeConfig(err)
}

// loadClientConfigFromKubeconfig parses the given kubeconfig bytes into a
// clientcmd.ClientConfig loader and resolves it into a *rest.Config. Both
// the resolved config and the loader are returned so that callers can retain
// the loader for authentication mechanisms - e.g. exec-based credential
// plugins - that require re-resolution on every request rather than a single
// static rest.Config.
func loadClientConfigFromKubeconfig(kubeconfig []byte) (*rest.Config, clientcmd.ClientConfig, error) {
	loader, err := clientcmd.NewClientConfigFromBytes(kubeconfig)
	if err != nil {
		return nil, nil, err
	}

	config, err := loader.ClientConfig()
	if err != nil {
		return nil, nil, err
	}

	return config, loader, nil
}

// ProcessConfig handles loading, validating, and optionally saving or returning a kubeconfig
func ProcessConfig(kubeConfig interface{}, outputPath string) (*clientcmdapi.Config, []byte, error) {
	var config *clientcmdapi.Config
	var err error

	// Load the Kubeconfig
	switch v := kubeConfig.(type) {
	case string:
		config, err = clientcmd.LoadFromFile(v)
	case []byte:
		config, err = clientcmd.Load(v)
	default:
		return nil, nil, ErrLoadConfig(fmt.Errorf("unsupported kubeConfig type %T", kubeConfig))
	}
	if err != nil {
		return nil, nil, ErrLoadConfig(err)
	}

	// Validate and Process the Config
	if err := clientcmdapi.MinifyConfig(config); err != nil {
		return nil, nil, ErrValidateConfig(err)
	}

	if err := clientcmdapi.FlattenConfig(config); err != nil {
		return nil, nil, ErrValidateConfig(err)
	}

	if err := clientcmd.Validate(*config); err != nil {
		return nil, nil, ErrValidateConfig(err)
	}

	// Convert the config to []byte
	configBytes, err := clientcmd.Write(*config)
	if err != nil {
		return nil, nil, utils.ErrConvertToByte(err)
	}

	//Save the Processed config to a file
	if outputPath != "" {
		if err := clientcmd.WriteToFile(*config, outputPath); err != nil {
			return nil, nil, utils.ErrWriteFile(err, outputPath)
		}
	}

	return config, configBytes, nil
}
