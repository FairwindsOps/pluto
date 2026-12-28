// Copyright 2022 FairwindsOps Inc
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Copyright 2020 Fairwinds
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License

package helm

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/thoas/go-funk"
	"helm.sh/helm/v4/pkg/release"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"

	"github.com/fairwindsops/pluto/v5/pkg/api"
	"github.com/fairwindsops/pluto/v5/pkg/kube"
)

// Helm represents all current releases that we can find in the cluster
type Helm struct {
	Releases  []*Release
	Kube      *kube.Kube
	Namespace string
	Instance  *api.Instance
}

// Release represents a single helm release
type Release struct {
	Name      string  `json:"name"`
	Namespace string  `json:"namespace"`
	Chart     *Chart  `json:"chart"`
	Manifest  string  `json:"manifest"`
	Hooks     []*Hook `json:"hooks"`
}

// Hook represents a single hook of a Helm release. Helm does not include hooks in the release manifest
type Hook struct {
	Manifest string `json:"manifest"`
}

// Chart represents a single helm chart
type Chart struct {
	Metadata *ChartMeta `json:"metadata"`
}

// ChartMeta is the metadata of a Helm chart
type ChartMeta struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// NewHelm returns a basic helm struct with the version of helm requested
func NewHelm(namespace string, kubeContext string, instance *api.Instance, kubeConfigPath string) (*Helm, error) {
	config, err := kube.GetConfigInstance(kubeContext, kubeConfigPath)
	if err != nil {
		return nil, err
	}

	return &Helm{
		Kube:      config,
		Namespace: namespace,
		Instance:  instance,
	}, nil
}

// NewHelmWithKubeClient returns a helm struct with version of helm requested
// and uses the passed in kube client as the cluster to operate on
func NewHelmWithKubeClient(version string, store string, namespace string, instance *api.Instance, kubeClient kubernetes.Interface) *Helm {
	return &Helm{
		Kube: &kube.Kube{
			Client: kubeClient,
		},
		Namespace: namespace,
		Instance:  instance,
	}
}

// FindVersions is the primary method in the package.
// As of helm 2 being deprecated, this is just a passthrough to getReleasesVersionThree. It has been
// left in place to ensure api backward compatibility.
func (h *Helm) FindVersions() error {
	return h.getReleasesVersionThree()
}

// getReleasesVersionThree retrieves deployed Helm releases from Secrets.
// ListDeployed already keeps only releases with status deployed.
func (h *Helm) getReleasesVersionThree() error {
	hs := driver.NewSecrets(h.Kube.Client.CoreV1().Secrets(h.Namespace))
	helmClient := storage.Init(hs)
	namespaces, err := h.Kube.Client.CoreV1().Namespaces().List(context.TODO(), metav1.ListOptions{})
	if err != nil {
		return err
	}
	releases, err := helmClient.ListDeployed()
	if err != nil {
		return err
	}
	for _, namespace := range namespaces.Items {
		ns := namespace.Name
		if h.Namespace != "" && ns != h.Namespace {
			continue
		}
		for _, r := range releases {
			acc, err := release.NewAccessor(r)
			if err != nil {
				return fmt.Errorf("error reading helm release: %w", err)
			}
			if acc.Namespace() != ns {
				continue
			}
			rel, err := helmToRelease(r)
			if err != nil {
				return fmt.Errorf("error converting helm r '%s/%s' to internal object\n   %w", acc.Namespace(), acc.Name(), err)
			}
			if funk.Contains(h.Releases, rel) {
				klog.Warningf("found duplicate release %s/%s in a deployed state - this may produce inconsistent results", rel.Namespace, rel.Name)
			}
			h.Releases = append(h.Releases, rel)
		}
	}
	if err := h.findVersions(); err != nil {
		return err
	}
	return nil
}

func (h *Helm) findVersions() error {
	for _, r := range h.Releases {
		klog.V(2).Infof("parsing r %s", r.Name)
		outList, err := h.checkForAPIVersion([]byte(r.Manifest))
		if err != nil {
			return fmt.Errorf("error parsing r '%s/%s'\n   %w", r.Namespace, r.Name, err)
		}
		for _, hook := range r.Hooks {
			hookList, err := h.checkForAPIVersion([]byte(hook.Manifest))
			if err != nil {
				return fmt.Errorf("error parsing hook of r '%s/%s'\n   %w", r.Namespace, r.Name, err)
			}
			outList = append(outList, hookList...)
		}
		for _, out := range outList {
			out.Name = r.Name + "/" + out.Name
			out.Namespace = r.Namespace
		}
		h.Instance.Outputs = append(h.Instance.Outputs, outList...)

	}
	return nil
}

// checkForAPIVersion calls the api pkg to parse our releases for deprecated APIs
func (h *Helm) checkForAPIVersion(manifest []byte) ([]*api.Output, error) {
	outputs, err := h.Instance.IsVersioned(manifest)
	if err != nil {
		return nil, err
	}
	if len(outputs) < 1 {
		return nil, nil
	}
	return outputs, nil
}

func helmToRelease(helmRelease any) (*Release, error) {
	jsonRel, err := json.Marshal(helmRelease)
	if err != nil {
		return nil, fmt.Errorf("error marshaling release: %s", err.Error())
	}
	return marshalToRelease(jsonRel)
}

// marshalToRelease marshals release data into the Pluto Release type so we have a common type regardless of helm version
func marshalToRelease(jsonRel []byte) (*Release, error) {
	var ret = new(Release)
	err := json.Unmarshal(jsonRel, ret)
	return ret, err
}
