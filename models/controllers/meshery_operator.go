package controllers

import (
	"context"
	"fmt"
	"sync"

	mesherykube "github.com/meshery/meshkit/utils/kubernetes"
	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/kubectl/pkg/polymorphichelpers"
)

type mesheryOperator struct {
	name           string
	status         MesheryControllerStatus
	client         *mesherykube.Client
	deploymentConf OperatorDeploymentConfig
	mx             sync.Mutex
}

type OperatorDeploymentConfig struct {
	GetHelmOverrides      func(delete bool) map[string]interface{}
	HelmChartRepo         string
	MesheryReleaseVersion string
}

func NewMesheryOperatorHandler(client *mesherykube.Client, deploymentConf OperatorDeploymentConfig) IMesheryController {
	return &mesheryOperator{
		name:           "MesheryOperator",
		status:         Unknown,
		client:         client,
		deploymentConf: deploymentConf,
	}
}

func (mo *mesheryOperator) GetName() string {
	return mo.name
}

func (mo *mesheryOperator) GetStatus() MesheryControllerStatus {
	if mo.readStatus() == Undeployed {
		return Undeployed
	}
	if mo.client == nil || mo.client.DynamicKubeClient == nil {
		return Unknown
	}
	// check if the deployment exists
	deployment, err := mo.client.DynamicKubeClient.Resource(schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}).Namespace("meshery").Get(context.TODO(), "meshery-operator", metav1.GetOptions{})
	if err != nil {
		if kubeerror.IsNotFound(err) {
			return mo.setStatusUnlessUndeployed(NotDeployed)
		}
		return Unknown
	}

	sv, err := polymorphichelpers.StatusViewerFor(deployment.GroupVersionKind().GroupKind())
	if err != nil {
		return mo.setStatusUnlessUndeployed(Unknown)
	}
	_, done, err := sv.Status(deployment, 0)
	if err != nil {
		return mo.setStatusUnlessUndeployed(Unknown)
	}
	if done {
		return mo.setStatusUnlessUndeployed(Deployed)
	}
	return mo.setStatusUnlessUndeployed(Deploying)
}

func (mo *mesheryOperator) Deploy(force bool) error {
	status := mo.GetStatus()
	if status == Undeployed && !force {
		return nil
	}
	if status == Deploying {
		return ErrDeployController(fmt.Errorf("already a Meshery Operator is being deployed"))
	}
	err := applyOperatorHelmChart(mo.deploymentConf.HelmChartRepo, mo.client, mo.deploymentConf.MesheryReleaseVersion, false, mo.deploymentConf.GetHelmOverrides(false))
	if err != nil {
		return ErrDeployController(err)
	}
	mo.setStatus(Deployed)
	return nil
}
func (mo *mesheryOperator) Undeploy() error {
	err := applyOperatorHelmChart(mo.deploymentConf.HelmChartRepo, mo.client, mo.deploymentConf.MesheryReleaseVersion, true, mo.deploymentConf.GetHelmOverrides(false))
	if err != nil {
		return ErrDeployController(err)
	}
	mo.setStatus(Undeployed)
	return nil
}

func (mo *mesheryOperator) GetPublicEndpoint() (string, error) {
	return "", nil
}

func (mo *mesheryOperator) GetVersion() (string, error) {
	deployment, err := mo.client.KubeClient.AppsV1().Deployments("meshery").Get(context.TODO(), "meshery-operator", metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return getImageVersionOfContainer(deployment.Spec.Template, "manager"), nil
}

func (mo *mesheryOperator) setStatus(st MesheryControllerStatus) {
	mo.mx.Lock()
	defer mo.mx.Unlock()
	mo.status = st
}

func (mo *mesheryOperator) setStatusUnlessUndeployed(st MesheryControllerStatus) MesheryControllerStatus {
	mo.mx.Lock()
	defer mo.mx.Unlock()
	if mo.status != Undeployed {
		mo.status = st
	}
	return mo.status
}

func (mo *mesheryOperator) readStatus() MesheryControllerStatus {
	mo.mx.Lock()
	defer mo.mx.Unlock()
	return mo.status
}

func (mo *mesheryOperator) GetEndpointForPort(portName string) (string, error) {
	return "", nil
}
