package storage

import (
	"log/slog"
	"testing"

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testCertsBaseDir    = "/var/run/dataplaneapi/storage/certs"
	testCertListBaseDir = "/var/run/dataplaneapi/storage/crt-lists"
	testLinkID          = "link1"
)

func newTestFlatCertificateStorage(t *testing.T) *FlatCertificateStorage {
	t.Helper()

	storage, err := NewFlatCertificateStorage(testCertsBaseDir, testCertListBaseDir, slog.Default(), testLinkID)
	require.NoError(t, err)
	require.NotNil(t, storage)

	flatStorage, ok := storage.(*FlatCertificateStorage)
	require.True(t, ok, "NewFlatCertificateStorage should return a *FlatCertificateStorage")

	return flatStorage
}

func TestFlatCertificateStorageCertPath(t *testing.T) {
	storage := newTestFlatCertificateStorage(t)

	tests := []struct {
		name      string
		secretKey client.ObjectKey
		want      futils.FilePath
	}{
		{
			name:      "namespace 1 / secret 1",
			secretKey: client.ObjectKey{Namespace: "namespace1", Name: "secret1"},
			want: futils.FilePath{
				Dir:      testCertsBaseDir,
				FileName: "link1_namespace1_secret1.pem",
			},
		},
		{
			name:      "namespace 1 / secret 2",
			secretKey: client.ObjectKey{Namespace: "namespace1", Name: "secret2"},
			want: futils.FilePath{
				Dir:      testCertsBaseDir,
				FileName: "link1_namespace1_secret2.pem",
			},
		},
		{
			name:      "namespace 2 / secret 2",
			secretKey: client.ObjectKey{Namespace: "namespace2", Name: "secret2"},
			want: futils.FilePath{
				Dir:      testCertsBaseDir,
				FileName: "link1_namespace2_secret2.pem",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, storage.CertPath(tt.secretKey))
		})
	}
}

func TestFlatCertificateStorageCertListPath(t *testing.T) {
	storage := newTestFlatCertificateStorage(t)

	tests := []struct {
		name                string
		virtualListenerName string
		want                futils.FilePath
	}{
		{
			name:                "virtual listener name 1",
			virtualListenerName: "listener1",
			want: futils.FilePath{
				Dir:      testCertListBaseDir,
				FileName: "link1_listener1.list",
			},
		},
		{
			name:                "virtual listener name 2",
			virtualListenerName: "listener2",
			want: futils.FilePath{
				Dir:      testCertListBaseDir,
				FileName: "link1_listener2.list",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, storage.CertListPath(tt.virtualListenerName))
		})
	}
}

func TestFlatCertificateStorageNewCrtListData(t *testing.T) {
	certPEM, keyPEM := testCertPEMs(t, "tls.example.com")
	storage := newTestFlatCertificateStorage(t)

	secret := func(namespace, name string) *corev1.Secret {
		return &corev1.Secret{
			Namespace: namespace,
			Name:      name,
			Data:      map[string][]byte{"tls.crt": certPEM, "tls.key": keyPEM},
		}
	}

	tests := []struct {
		name                string
		virtualListenerName string
		secrets             map[client.ObjectKey]*corev1.Secret
		wantContent         []string
	}{
		{
			name:                "no secret",
			virtualListenerName: "listener1",
			secrets:             map[client.ObjectKey]*corev1.Secret{},
			wantContent:         []string{},
		},
		{
			name:                "single secret",
			virtualListenerName: "listener1",
			secrets: map[client.ObjectKey]*corev1.Secret{
				{Namespace: "namespace1", Name: "secret1"}: secret("namespace1", "secret1"),
			},
			wantContent: []string{
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret1.pem",
			},
		},
		{
			name:                "multiple secrets are sorted",
			virtualListenerName: "listener2",
			secrets: map[client.ObjectKey]*corev1.Secret{
				{Namespace: "namespace2", Name: "secret1"}: secret("namespace2", "secret1"),
				{Namespace: "namespace1", Name: "secret2"}: secret("namespace1", "secret2"),
				{Namespace: "namespace1", Name: "secret1"}: secret("namespace1", "secret1"),
			},
			wantContent: []string{
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret1.pem",
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret2.pem",
				"/var/run/dataplaneapi/storage/certs/link1_namespace2_secret1.pem",
			},
		},
		{
			name:                "a bundle member is listed next to the canonical file",
			virtualListenerName: "listener1",
			secrets: map[client.ObjectKey]*corev1.Secret{
				{Namespace: "namespace1", Name: "secret1"}: {Namespace: "namespace1", Name: "secret1", Data: map[string][]byte{
					"tls.crt": certPEM, "tls.key": keyPEM,
					"rsa.crt": certPEM, "rsa.key": keyPEM,
				}},
			},
			wantContent: []string{
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret1.pem",
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret1.pem.rsa",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			crtList := storage.NewCrtListData(tt.virtualListenerName, tt.secrets)

			require.Equal(t, storage.CertListPath(tt.virtualListenerName), crtList.Path)
			require.Equal(t, tt.wantContent, crtList.Content)
			require.True(t, crtList.ReloadNeeded)
			require.Empty(t, crtList.ImpactedFrontends)
			require.Empty(t, crtList.ImpactedListeners)
		})
	}
}
