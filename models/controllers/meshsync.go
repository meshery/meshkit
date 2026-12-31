package controllers

import (
	"context"
	"sync"

	opClient "github.com/meshery/meshery-operator/pkg/client"
	mesherykube "github.com/meshery/meshkit/utils/kubernetes"
	v1 "k8s.io/api/core/v1"
	kubeerror "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/kubectl/pkg/polymorphichelpers"
)

type meshsync struct {
	name    string
	status  MesheryControllerStatus
	kclient *mesherykube.Client
	mx      sync.Mutex
}

func NewMeshsyncHandler(kubernetesClient *mesherykube.Client) IMesheryController {
	return &meshsync{
		name:    "MeshSync",
		status:  Unknown,
		kclient: kubernetesClient,
	}
}

func (ms *meshsync) GetName() string {
	return ms.name
}

func (ms *meshsync) GetStatus() MesheryControllerStatus {
	if ms.kclient == nil {
		return Unknown
	}
	operatorClient, err := opClient.New(rest.CopyConfig(&ms.kclient.RestConfig))
	if err != nil || operatorClient == nil {
		return Unknown
	}
	// TODO: Confirm if the presence of operator is needed to use the operator client sdk
	_, err = operatorClient.CoreV1Alpha1().MeshSyncs("meshery").Get(context.TODO(), "meshery-meshsync", metav1.GetOptions{})

	if err == nil {
		return ms.updateStatusFromPods()
	} else {
		if kubeerror.IsNotFound(err) {
			ms.setStatus(Undeployed)
			return Undeployed
		}
		if ms.kclient.DynamicKubeClient == nil {
			ms.setStatus(Unknown)
			return Unknown
		}
		// when we are not able to get meshSync resource from OperatorClient, we try to get it using kubernetes client
		meshSync, err := ms.kclient.DynamicKubeClient.Resource(schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}).Namespace("meshery").Get(context.TODO(), "meshery-meshsync", metav1.GetOptions{})
		if err != nil {
			// if the resource is not found, then it is NotDeployed
			if kubeerror.IsNotFound(err) {
				ms.setStatus(Undeployed)
				return Undeployed
			}
			return Unknown
		}
		ms.setStatus(Deploying)
		sv, err := polymorphichelpers.StatusViewerFor(meshSync.GroupVersionKind().GroupKind())
		if err != nil {
			ms.setStatus(Unknown)
			return Unknown
		}
		_, done, err := sv.Status(meshSync, 0)
		if err != nil {
			ms.setStatus(Unknown)
			return Unknown
		}
		if done {
			ms.setStatus(Deployed)
			return Deployed
		}
		return Deploying
	}
}

func (ms *meshsync) updateStatusFromPods() MesheryControllerStatus {
	status := Enabled
	ms.setStatus(status)
	if ms.kclient == nil || ms.kclient.KubeClient == nil {
		ms.setStatus(Unknown)
		return Unknown
	}
	meshSyncPod, errMeshery := ms.kclient.KubeClient.CoreV1().Pods("meshery").List(context.TODO(), metav1.ListOptions{
		LabelSelector: "component=meshsync",
	})

	if errMeshery != nil || meshSyncPod == nil {
		if kubeerror.IsNotFound(errMeshery) {
			ms.setStatus(Enabled)
			return Enabled
		}
		ms.setStatus(Unknown)
		return Unknown
	}

	for _, pod := range meshSyncPod.Items {
		switch pod.Status.Phase {
		case v1.PodRunning:
			ms.setStatus(Running)
			broker := NewMesheryBrokerHandler(ms.kclient)
			brokerEndpoint, err := broker.GetEndpointForPort(brokerMonitoringPortName)
			if err != nil {
				return Running
			}
			if ConnectivityTest(MeshSync, brokerEndpoint) {
				ms.setStatus(Connected)
				return Connected
			}
			return Running
		default:
			status = Deployed
			ms.setStatus(Deployed)
		}
	}
	return status
}

func (ms *meshsync) setStatus(st MesheryControllerStatus) {
	ms.mx.Lock()
	defer ms.mx.Unlock()
	ms.status = st
}

//nolint:unused // readStatus is only called from status_test.go; test files are excluded from this linter.
func (ms *meshsync) readStatus() MesheryControllerStatus {
	ms.mx.Lock()
	defer ms.mx.Unlock()
	return ms.status
}

func (ms *meshsync) Deploy(force bool) error {
	// deploying the operator will deploy meshsync. Right now, we don't need to implement this functionality. But we may implement in the future
	return nil
}
func (ms *meshsync) Undeploy() error {
	// currently we do not allow the manual undeployment of meshsync
	return nil
}

func (ms *meshsync) GetPublicEndpoint() (string, error) {
	return "", nil
}

func (ms *meshsync) GetVersion() (string, error) {
	meshsyncclient, err := opClient.New(&ms.kclient.RestConfig)
	if err != nil {
		return "", err
	}

	meshsyncresource, err := meshsyncclient.CoreV1Alpha1().MeshSyncs("meshery").Get(context.TODO(), "meshery-meshsync", metav1.GetOptions{})

	if err != nil {
		return "", err
	}

	return meshsyncresource.Spec.Version, nil
}

func (mb *meshsync) GetEndpointForPort(portName string) (string, error) {
	return "", nil
}
