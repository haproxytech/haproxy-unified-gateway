// Copyright 2026 HAProxy Technologies LLC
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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"maps"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/conditions/generic"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/store"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func newTestKeyPairPEM(t *testing.T, commonName string) (certPEM, keyPEM string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func tlsSecret(namespace, name, cert, key string) *v1.Secret {
	return &v1.Secret{
		Namespace: namespace, Name: name,
		Data: map[string][]byte{v1.TLSCertKey: []byte(cert), v1.TLSPrivateKeyKey: []byte(key)},
	}
}

func TestGatewayCertificateRefRejectsMismatchedKey(t *testing.T) {
	cert, key := newTestKeyPairPEM(t, "tls.example.com")
	_, unrelated := newTestKeyPairPEM(t, "other.example.com")
	gw := &Gateway{K8sResource: &gatewayv1.Gateway{Namespace: "ns", Name: "gw"}, Valid: true}
	listener := &Listener{K8sResource: gatewayv1.Listener{
		Protocol: gatewayv1.HTTPSProtocolType,
		TLS:      &gatewayv1.ListenerTLSConfig{CertificateRefs: []gatewayv1.SecretObjectReference{{Name: "site"}}},
	}}
	secret := tlsSecret("ns", "site", cert, unrelated)
	// A valid optional member cannot replace an invalid canonical pair.
	secret.Data["ecdsa.crt"], secret.Data["ecdsa.key"] = []byte(cert), []byte(key)
	secrets := map[client.ObjectKey]*Secret{client.ObjectKeyFromObject(secret): NewSecret(secret)}
	listener.checkCertificateRefs(gw, secrets, &ReferenceGrantManager{})
	condition, ok := listener.CheckSecret.Conditions.GetCondition(generic.ConditionType(gatewayv1.ListenerConditionResolvedRefs))
	require.True(t, ok)
	require.Equal(t, string(gatewayv1.ListenerReasonInvalidCertificateRef), condition.Reason)
}

func newTestCertificateBuilder(t *testing.T) *CertificateBuilderImpl {
	t.Helper()
	files, err := storage.NewDefaultCertificateStorage(t.TempDir(), t.TempDir(), slog.New(slog.DiscardHandler), "test")
	require.NoError(t, err)
	return &CertificateBuilderImpl{
		ControllerStore: &ControllerStore{
			ClusterStore:   &store.ClusterStore{Updates: store.NewClusterUpdates()},
			GateTree:       NewGateTree(),
			CertUpdates:    &CertUpdates{},
			CrtListUpdates: &CrtListUpdates{},
		},
		certStorage: files,
	}
}

func TestCertificateFileTransitions(t *testing.T) {
	cert, key := newTestKeyPairPEM(t, "tls.example.com")
	otherCert, otherKey := newTestKeyPairPEM(t, "renewed.example.com")
	base := tlsSecret("ns", "site", cert, key)
	bundle := base.DeepCopy()
	bundle.Data["ecdsa.crt"] = []byte(otherCert)
	bundle.Data["ecdsa.key"] = []byte(otherKey)
	renewed := tlsSecret("ns", "site", otherCert, otherKey)
	broken := bundle.DeepCopy()
	delete(broken.Data, "ecdsa.key")
	invalid := tlsSecret("ns", "site", cert, otherKey)
	const basePEM = "test_ns_site.pem"
	const extra = basePEM + ".ecdsa"
	tests := []struct {
		name                      string
		old, current              *v1.Secret
		created, updated, deleted []string
	}{
		{"create bundle", nil, bundle, []string{basePEM, extra}, nil, nil},
		{"no change", base, base.DeepCopy(), nil, nil, nil},
		{"renew without bundle", base, renewed, nil, []string{basePEM}, nil},
		{"add member", base, bundle, []string{extra}, nil, nil},
		{"remove member", bundle, base, nil, nil, []string{extra}},
		{"drop invalid member", bundle, broken, nil, nil, []string{extra}},
		{"renew and remove member", bundle, renewed, nil, []string{basePEM}, []string{extra}},
		{"delete bundle", bundle, nil, nil, nil, []string{basePEM, extra}},
		{"invalid to valid", invalid, base, []string{basePEM}, nil, nil},
		{"valid to invalid", base, invalid, nil, nil, []string{basePEM}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := newTestCertificateBuilder(t)
			b.ResetCertificateUpdates()
			changed := b.diffSecretFiles(tc.old, tc.current)
			require.Equal(t, len(tc.created)+len(tc.deleted) > 0, changed)
			require.ElementsMatch(t, tc.created, slices.Collect(maps.Keys(b.CertUpdates.Created)))
			require.ElementsMatch(t, tc.updated, slices.Collect(maps.Keys(b.CertUpdates.Updated)))
			require.ElementsMatch(t, tc.deleted, slices.Collect(maps.Keys(b.CertUpdates.Deleted)))
			for _, removed := range b.CertUpdates.Deleted {
				require.Nil(t, removed.Data)
			}
		})
	}
}

func TestCertificateLastReferenceRemovedInSameBatch(t *testing.T) {
	cert, key := newTestKeyPairPEM(t, "tls.example.com")
	old := tlsSecret("ns", "site", cert, key)
	old.Data["ecdsa.crt"], old.Data["ecdsa.key"] = []byte(cert), []byte(key)
	id := client.ObjectKeyFromObject(old)
	refs := map[client.ObjectKey]map[client.ObjectKey]struct{}{id: {}}
	for _, status := range []store.Status{store.StatusUnchanged, store.StatusDeleted, store.StatusUpserted} {
		t.Run("dereference/"+string(status), func(t *testing.T) {
			b := newTestCertificateBuilder(t)
			b.ResetCertificateUpdates()
			b.GateTree.Secrets[id] = NewSecret(old)
			if status != store.StatusUnchanged {
				update := store.Update[*v1.Secret]{OldObject: old, Status: status}
				if status == store.StatusUpserted {
					update.NewObject = tlsSecret("ns", "site", cert, key)
				}
				b.ClusterStore.Updates.Secrets[id] = update
				b.GateTree.Secrets[id] = NewSecret(update.NewObject)
			}
			b.diffReferencedSecrets(refs, nil)
			require.ElementsMatch(t, []string{"test_ns_site.pem", "test_ns_site.pem.ecdsa"}, slices.Collect(maps.Keys(b.CertUpdates.Deleted)))
			require.Empty(t, b.CertUpdates.Created)
			require.Empty(t, b.CertUpdates.Updated)
		})
	}
}

func TestSharedCrtListTracksBundleMembership(t *testing.T) {
	b := newTestCertificateBuilder(t)
	cert, key := newTestKeyPairPEM(t, "tls.example.com")
	a, site := tlsSecret("ns", "alpha", cert, key), tlsSecret("ns", "site", cert, key)
	aID, id := client.ObjectKeyFromObject(a), client.ObjectKeyFromObject(site)
	b.GateTree.Secrets[aID] = NewSecret(a)
	refs := map[client.ObjectKey]map[client.ObjectKey]struct{}{aID: {}, id: {}}
	listeners := map[string]map[client.ObjectKey]struct{}{"shared": {aID: {}, id: {}}, "other": {aID: {}}}
	update := func(old, next *v1.Secret) {
		b.ResetCertificateUpdates()
		b.ResetCrtListUpdates()
		b.GateTree.Secrets[id] = NewSecret(next)
		b.ClusterStore.Updates.Secrets[id] = store.Update[*v1.Secret]{OldObject: old, NewObject: next, Status: store.StatusUpserted}
		b.diffCrtLists(listeners, listeners, b.diffReferencedSecrets(refs, refs))
		require.Empty(t, b.CrtListUpdates.Created)
		require.Empty(t, b.CrtListUpdates.Deleted)
	}
	bundle := site.DeepCopy()
	bundle.Data["ecdsa.crt"], bundle.Data["ecdsa.key"] = []byte(cert), []byte(key)
	basePath := b.certStorage.CertPath(id).FullPath()
	otherPath := b.certStorage.CertPath(aID).FullPath()
	update(site, bundle)
	require.Len(t, b.CrtListUpdates.Updated, 1)
	require.Equal(t, []string{otherPath, basePath, basePath + ".ecdsa"}, b.CrtListUpdates.Updated["test_shared.list"].Content)
	update(bundle, site)
	require.Len(t, b.CrtListUpdates.Updated, 1)
	require.Equal(t, []string{otherPath, basePath}, b.CrtListUpdates.Updated["test_shared.list"].Content)
	update(site, site.DeepCopy())
	require.Empty(t, b.CrtListUpdates.Updated)
}
