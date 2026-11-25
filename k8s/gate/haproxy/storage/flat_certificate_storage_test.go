package storage

import (
	"log/slog"
	"testing"

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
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
	storage := newTestFlatCertificateStorage(t)

	tests := []struct {
		name                string
		virtualListenerName string
		secretKeys          map[client.ObjectKey]struct{}
		wantContent         []string
	}{
		{
			name:                "no secret keys",
			virtualListenerName: "listener1",
			secretKeys:          map[client.ObjectKey]struct{}{},
			wantContent:         []string{},
		},
		{
			name:                "single secret key",
			virtualListenerName: "listener1",
			secretKeys: map[client.ObjectKey]struct{}{
				{Namespace: "namespace1", Name: "secret1"}: {},
			},
			wantContent: []string{
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret1.pem",
			},
		},
		{
			name:                "multiple secret keys are sorted",
			virtualListenerName: "listener2",
			secretKeys: map[client.ObjectKey]struct{}{
				{Namespace: "namespace2", Name: "secret1"}: {},
				{Namespace: "namespace1", Name: "secret2"}: {},
				{Namespace: "namespace1", Name: "secret1"}: {},
			},
			wantContent: []string{
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret1.pem",
				"/var/run/dataplaneapi/storage/certs/link1_namespace1_secret2.pem",
				"/var/run/dataplaneapi/storage/certs/link1_namespace2_secret1.pem",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			crtList := storage.NewCrtListData(tt.virtualListenerName, tt.secretKeys)

			require.Equal(t, storage.CertListPath(tt.virtualListenerName), crtList.Path)
			require.Equal(t, tt.wantContent, crtList.Content)
			require.True(t, crtList.ReloadNeeded)
			require.Empty(t, crtList.ImpactedFrontends)
			require.Empty(t, crtList.ImpactedListeners)
		})
	}
}

func TestFlatCertificateStorageNewCertificateData(t *testing.T) {
	storage := newTestFlatCertificateStorage(t)

	secret := func(entries map[string][]byte) *corev1.Secret {
		return &corev1.Secret{
			Namespace: "namespace1",
			Name:      "secret1",
			Data:      entries,
		}
	}

	certPath := func(fileName string) futils.FilePath {
		return futils.FilePath{Dir: testCertsBaseDir, FileName: fileName}
	}

	tests := []struct {
		name    string
		secret  *corev1.Secret
		want    certificate.CertificateData
		wantErr bool
	}{
		{
			name: "tls certificate",
			secret: secret(map[string][]byte{
				"tls.key": []byte("KEY"),
				"tls.crt": []byte("CRT"),
			}),
			want: certificate.NewCertificateData(
				certPath("link1_namespace1_secret1.pem"),
				[]byte("KEY\nCRT"),
			),
		},
		{
			name: "tls key already ends with a newline",
			secret: secret(map[string][]byte{
				"tls.key": []byte("KEY\n"),
				"tls.crt": []byte("CRT"),
			}),
			want: certificate.NewCertificateData(
				certPath("link1_namespace1_secret1.pem"),
				[]byte("KEY\nCRT"),
			),
		},
		{
			name: "rsa certificate bundle",
			secret: secret(map[string][]byte{
				"rsa.key": []byte("RSAKEY"),
				"rsa.crt": []byte("RSACRT"),
			}),
			want: certificate.NewCertificateData(
				certPath("link1_namespace1_secret1.pem.rsa"),
				[]byte("RSAKEY\nRSACRT"),
			),
		},
		{
			name: "ecdsa certificate bundle",
			secret: secret(map[string][]byte{
				"ecdsa.key": []byte("ECDSAKEY"),
				"ecdsa.crt": []byte("ECDSACRT"),
			}),
			want: certificate.NewCertificateData(
				certPath("link1_namespace1_secret1.pem.ecdsa"),
				[]byte("ECDSAKEY\nECDSACRT"),
			),
		},
		{
			name: "dsa certificate bundle",
			secret: secret(map[string][]byte{
				"dsa.key": []byte("DSAKEY"),
				"dsa.crt": []byte("DSACRT"),
			}),
			want: certificate.NewCertificateData(
				certPath("link1_namespace1_secret1.pem.dsa"),
				[]byte("DSAKEY\nDSACRT"),
			),
		},
		{
			name: "last bundle type wins when all are present",
			secret: secret(map[string][]byte{
				"tls.key":   []byte("TLSKEY"),
				"tls.crt":   []byte("TLSCRT"),
				"rsa.key":   []byte("RSAKEY"),
				"rsa.crt":   []byte("RSACRT"),
				"ecdsa.key": []byte("ECDSAKEY"),
				"ecdsa.crt": []byte("ECDSACRT"),
				"dsa.key":   []byte("DSAKEY"),
				"dsa.crt":   []byte("DSACRT"),
			}),
			want: certificate.NewCertificateData(
				certPath("link1_namespace1_secret1.pem.dsa"),
				[]byte("DSAKEY\nDSACRT"),
			),
		},
		{
			name: "missing private key",
			secret: secret(map[string][]byte{
				"tls.crt": []byte("CRT"),
			}),
			wantErr: true,
		},
		{
			name: "missing certificate",
			secret: secret(map[string][]byte{
				"tls.key": []byte("KEY"),
			}),
			wantErr: true,
		},
		{
			name:    "empty secret data",
			secret:  secret(map[string][]byte{}),
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := storage.NewCertificateData(tt.secret)

			if tt.wantErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), "certificate or private key missing in namespace1/secret1")
				require.Equal(t, certificate.CertificateData{}, got)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}
