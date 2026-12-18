// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package haproxy

import (
	"maps"
	"slices"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
)

// processCertificates carries the certificate and crt-list changes of the cycle
// into the diff set. Writing the files and pushing them to the runtime belongs
// to the applier: a Gate library embedded elsewhere must not touch either.
func (b *HaproxyConfMgrImpl) processCertificates() error {
	crtListUpdates := b.controllerStore.CrtListUpdates

	b.configuration.diffs.Created.CrtLists = cloneMapValues(crtListUpdates.Created, cloneCrtListData)
	b.configuration.diffs.Updated.CrtLists = cloneMapValues(crtListUpdates.Updated, cloneCrtListData)
	b.configuration.diffs.Deleted.CrtLists = cloneMapValues(crtListUpdates.Deleted, cloneCrtListData)

	crtUpdates := b.controllerStore.CertUpdates
	b.configuration.diffs.Created.Certs = cloneMapValues(crtUpdates.Created, cloneCertificateData)
	b.configuration.diffs.Updated.Certs = cloneMapValues(crtUpdates.Updated, cloneCertificateData)
	b.configuration.diffs.Deleted.Certs = cloneMapValues(crtUpdates.Deleted, cloneCertificateData)

	return nil
}

// cloneMapValues copies a map and clones each value so the diff owns slices and
// nested maps instead of sharing them with the tree store.
func cloneMapValues[K comparable, V any](source map[K]V, clone func(V) V) map[K]V {
	if source == nil {
		return nil
	}
	cloned := make(map[K]V, len(source))
	for key, value := range source {
		cloned[key] = clone(value)
	}
	return cloned
}

func cloneCertificateData(data certificate.CertificateData) certificate.CertificateData {
	data.Data = slices.Clone(data.Data)
	return data
}

func cloneCrtListData(data certificate.CrtListData) certificate.CrtListData {
	data.Content = slices.Clone(data.Content)
	data.ImpactedFrontends = maps.Clone(data.ImpactedFrontends)
	data.ImpactedListeners = maps.Clone(data.ImpactedListeners)
	return data
}
