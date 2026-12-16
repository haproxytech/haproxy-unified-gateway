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
package tree

import (
	"bytes"
	"maps"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	objtypes "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/object-types"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	utilsk8s "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils-k8s"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ Builder = &CertificateBuilderImpl{}

type CertificateBuilderImpl struct {
	// certStorage computes the certificate and crt-list payload: file paths and
	// content. It writes nothing here; the applier owns delivery.
	certStorage storage.CertificateStorage
	*ControllerStore
}

func NewCertificateBuilder(controllerStore *ControllerStore, certStorage storage.CertificateStorage) Builder {
	return &CertificateBuilderImpl{ControllerStore: controllerStore, certStorage: certStorage}
}

// ComputeTreeUpdates describes the desired files. Only the applier touches disk.
func (b *CertificateBuilderImpl) ComputeTreeUpdates() {
	gatewayKind := b.ExtractGVK(objtypes.ObjectTypeGateway)
	current := b.ReferencedObjects.ReferencedSecrets.AllReferenced(gatewayKind)
	previous := b.ReferencedObjects.PreviousReferencedSecrets.AllReferenced(gatewayKind)
	changedPaths := b.diffReferencedSecrets(previous, current)
	b.diffCrtLists(b.previousSecretsPerVirtualListener(), b.secretsPerVirtualListener(current), changedPaths)
}

func (*CertificateBuilderImpl) CleanTreeUpdates() {}

// diffReferencedSecrets returns the Secrets whose set of PEM paths changed.
// Renewing a pair in place changes the certificate but not its crt-list entry.
func (b *CertificateBuilderImpl) diffReferencedSecrets(
	previous, current map[client.ObjectKey]map[client.ObjectKey]struct{},
) map[client.ObjectKey]struct{} {
	changedPaths := make(map[client.ObjectKey]struct{})
	for key := range previous {
		if _, stillReferenced := current[key]; stillReferenced {
			continue
		}
		// A Secret may have changed or been deleted in the same batch as
		// its last reference. Remove the files of the pre-batch version.
		old := b.currentSecret(key)
		if update, ok := b.ClusterStore.Updates.Secrets[key]; ok {
			old = update.OldObject
		}
		b.diffSecretFiles(old, nil)
	}
	for key := range current {
		var old *v1.Secret
		if _, alreadyReferenced := previous[key]; alreadyReferenced {
			update, changed := b.ClusterStore.Updates.Secrets[key]
			if !changed {
				continue
			}
			old = update.OldObject
		}
		if b.diffSecretFiles(old, b.currentSecret(key)) {
			changedPaths[key] = struct{}{}
		}
	}
	return changedPaths
}

func (b *CertificateBuilderImpl) currentSecret(key client.ObjectKey) *v1.Secret {
	secret := b.GateTree.Secrets[key]
	if secret == nil || secret.TreeStatus.Status == store.StatusDeleted {
		return nil
	}
	return secret.K8sResource
}

func (b *CertificateBuilderImpl) secretFiles(secret *v1.Secret) []certificate.CertificateData {
	if secret == nil {
		return nil
	}
	files, err := b.certStorage.NewCertificateData(secret)
	if err != nil {
		// The listener check rejects an unusable Secret. It owns no files.
		return nil
	}
	return files
}

// A single Secret update can add, renew and remove different bundle members.
// Diff the files, not the Secret or the set of all possible suffixes.
func (b *CertificateBuilderImpl) diffSecretFiles(old, current *v1.Secret) bool {
	previous := make(map[string]certificate.CertificateData)
	for _, cert := range b.secretFiles(old) {
		previous[cert.MapKey()] = cert
	}
	pathsChanged := false
	for _, cert := range b.secretFiles(current) {
		key := cert.MapKey()
		prior, exists := previous[key]
		delete(previous, key)
		switch {
		case !exists:
			b.addCreatedCertificate(cert)
			pathsChanged = true
		case !bytes.Equal(prior.Data, cert.Data):
			b.addUpdatedCertificate(cert)
		}
	}
	for _, cert := range previous {
		b.addDeletedCertificate(certificate.NewCertificateData(cert.Path, nil))
	}
	return pathsChanged || len(previous) != 0
}

func (b *CertificateBuilderImpl) secretsPerVirtualListener(mapSecret2Listeners map[client.ObjectKey]map[client.ObjectKey]struct{}) map[string]map[client.ObjectKey]struct{} {
	secretsPerVirtualListener := make(map[string]map[client.ObjectKey]struct{})
	for secretKey, listenerKeys := range mapSecret2Listeners {
		for listenerKey := range listenerKeys {
			listener := b.GetListenerForKey(listenerKey)
			if listener == nil {
				continue
			}
			virtualListenerName := listener.VirtualListenerName
			if virtualListenerName == "" {
				continue
			}
			if _, ok := secretsPerVirtualListener[virtualListenerName]; !ok {
				secretsPerVirtualListener[virtualListenerName] = make(map[client.ObjectKey]struct{})
			}
			secretsPerVirtualListener[virtualListenerName][secretKey] = struct{}{}
		}
	}
	return secretsPerVirtualListener
}

// previousSecretsPerVirtualListener rebuilds the previous virtual-listener→secret mapping
// directly from GateTree.PreviousVirtualListeners instead of re-deriving it from the
// previousReferencedSecrets index via GetListenerForKey.
//
// The indirect path breaks when a gateway is deleted: gateway.reset() clears g.Listeners
// before the certificate builder runs, so GetListenerForKey returns nil and the deleted
// gateway's secrets are silently dropped from the previous mapping. That causes
// diffCrtLists to see no removed secrets and skip the crt-list update, leaving a
// stale entry in the .list file that points to the already-deleted PEM.
//
// PreviousVirtualListeners holds *Listener values from the previous cycle. Those Listener
// objects are referenced by the slice in each VirtualListener and survive gateway.reset()
// because reset only replaces g.Listeners (the map on the Gateway), not the Listener
// objects themselves.
func (b *CertificateBuilderImpl) previousSecretsPerVirtualListener() map[string]map[client.ObjectKey]struct{} {
	result := make(map[string]map[client.ObjectKey]struct{})
	for vlName, vl := range b.GateTree.PreviousVirtualListeners {
		for _, listener := range vl.Listeners {
			if listener.K8sResource.TLS == nil {
				continue
			}
			for _, certRef := range listener.K8sResource.TLS.CertificateRefs {
				if !utilsk8s.IsSecretGroupKindSupported(certRef) {
					continue
				}
				ns := listener.Owner.Namespace
				if certRef.Namespace != nil {
					ns = string(*certRef.Namespace)
				}
				secretKey := client.ObjectKey{Namespace: ns, Name: string(certRef.Name)}
				if _, ok := result[vlName]; !ok {
					result[vlName] = make(map[client.ObjectKey]struct{})
				}
				result[vlName][secretKey] = struct{}{}
			}
		}
	}
	return result
}

// Rebuild a list only when its references or the files behind them change.
// A list shared by several listeners must retain the unchanged Secrets too.
func (b *CertificateBuilderImpl) diffCrtLists(
	previous, current map[string]map[client.ObjectKey]struct{}, changedPaths map[client.ObjectKey]struct{},
) {
	for name := range previous {
		if _, exists := current[name]; !exists {
			b.addDeletedCrtList(b.certStorage.NewCrtListData(name, nil))
		}
	}
	for name, keys := range current {
		oldKeys, existed := previous[name]
		if existed && maps.Equal(oldKeys, keys) && !hasChangedPaths(keys, changedPaths) {
			continue
		}
		secrets := make(map[client.ObjectKey]*v1.Secret, len(keys))
		for key := range keys {
			if secret := b.currentSecret(key); secret != nil {
				secrets[key] = secret
			}
		}
		list := b.certStorage.NewCrtListData(name, secrets)
		switch {
		case len(list.Content) == 0:
			if existed {
				b.addDeletedCrtList(list)
			}
		case existed:
			b.addUpdatedCrtList(list)
		default:
			b.addCreatedCrtList(list)
		}
	}
}

func hasChangedPaths(keys, changedPaths map[client.ObjectKey]struct{}) bool {
	for key := range keys {
		if _, changed := changedPaths[key]; changed {
			return true
		}
	}
	return false
}
