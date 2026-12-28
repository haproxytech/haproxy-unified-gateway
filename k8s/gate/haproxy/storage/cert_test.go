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

package storage

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// testCertPEMs returns a self-signed certificate and its private key, encoded
// the way a Kubernetes TLS Secret carries them.
func testCertPEMs(t *testing.T, commonName string) (certPEM, keyPEM []byte) {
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

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// certificateStorages builds one instance of every layout, so a behaviour is
// asserted for both: an embedder's layout and the one HUG writes must both keep
// the files and the crt-list in step.
func certificateStorages(t *testing.T) map[string]CertificateStorageAll {
	t.Helper()

	baseDir := t.TempDir()
	defaultStorage, err := NewCertificateStorage(
		testLogger(), StructureTypeCertDefault, testLinkID,
		filepath.Join(baseDir, "certs"), filepath.Join(baseDir, "crt-lists"),
	)
	require.NoError(t, err)

	flatStorage, err := NewCertificateStorage(
		testLogger(), StructureTypeCertFlat, testLinkID,
		filepath.Join(baseDir, "flat-certs"), filepath.Join(baseDir, "flat-crt-lists"),
	)
	require.NoError(t, err)

	return map[string]CertificateStorageAll{
		"default": defaultStorage,
		"flat":    flatStorage,
	}
}

func testSecret(data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{Namespace: "namespace1", Name: "secret1", Data: data}
}

// An invalid replacement must not change the file used by the last commit.
func TestCrtListRejectsIncompleteReplacement(t *testing.T) {
	for name, storage := range certificateStorages(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			good := filepath.Join(dir, "good.pem")
			require.NoError(t, os.WriteFile(good, []byte("pem"), 0o600))
			list := storage.CertListPath("shared")
			write := func(entries ...string) error {
				return storage.WriteCrtListOnDisk(certificate.NewCrtListData(list, entries))
			}
			require.NoError(t, write(good))
			missing := filepath.Join(dir, "missing.pem")
			require.ErrorIs(t, write(good, missing), os.ErrNotExist)
			require.Error(t, write())
			require.Error(t, write(dir))
			require.Equal(t, []string{good}, readCrtList(t, list))
		})
	}
}

// TestNewCertificateDataWritesOneFilePerPair checks that a Secret carrying
// bundle members produces every one of them: keeping a single CertificateData
// dropped the tls pair, which is the file the crt-list names.
func TestNewCertificateDataWritesOneFilePerPair(t *testing.T) {
	tlsCert, tlsKey := testCertPEMs(t, "tls.example.com")
	rsaCert, rsaKey := testCertPEMs(t, "rsa.example.com")

	for name, storage := range certificateStorages(t) {
		t.Run(name, func(t *testing.T) {
			secret := testSecret(map[string][]byte{
				"tls.crt": tlsCert, "tls.key": tlsKey,
				"rsa.crt": rsaCert, "rsa.key": rsaKey,
			})
			secretKey := client.ObjectKey{Namespace: secret.Namespace, Name: secret.Name}
			base := storage.CertPath(secretKey)

			got, err := storage.NewCertificateData(secret)
			require.NoError(t, err)
			require.Len(t, got, 2)

			// The canonical pair comes first: it is the file the crt-list names.
			require.Equal(t, base, got[0].Path)
			require.Equal(t, certContent(tlsKey, tlsCert), got[0].Data)

			// A bundle member is a sibling in the same directory: the name is
			// built from the file name, never from the full path, which would
			// duplicate Dir.
			require.Equal(t, base.Dir, got[1].Path.Dir)
			require.Equal(t, base.FileName+".rsa", got[1].Path.FileName)
			require.Equal(t, filepath.Join(base.Dir, base.FileName+".rsa"), got[1].Path.FullPath())
			require.Equal(t, certContent(rsaKey, rsaCert), got[1].Data)
		})
	}
}

// TestNewCertificateDataRefusesUnusableSecret checks the one rule the crt-list
// relies on: when NewCertificateData fails, no file exists for the Secret and
// no entry names it.
func TestNewCertificateDataRefusesUnusableSecret(t *testing.T) {
	certPEM, keyPEM := testCertPEMs(t, "tls.example.com")
	rsaCert, rsaKey := testCertPEMs(t, "rsa.example.com")
	_, otherKey := testCertPEMs(t, "other.example.com")

	tests := []struct {
		name    string
		data    map[string][]byte
		wantErr string
	}{
		{
			name:    "no pair at all",
			data:    map[string][]byte{},
			wantErr: "tls.crt and tls.key must be provided together",
		},
		{
			name:    "certificate without key",
			data:    map[string][]byte{"tls.crt": certPEM},
			wantErr: "tls.crt and tls.key must be provided together",
		},
		{
			name:    "key without certificate",
			data:    map[string][]byte{"tls.key": keyPEM},
			wantErr: "tls.crt and tls.key must be provided together",
		},
		{
			name:    "bundle members alone are not a certificate",
			data:    map[string][]byte{"rsa.crt": rsaCert, "rsa.key": rsaKey},
			wantErr: "tls.crt and tls.key must be provided together",
		},
		{
			name:    "certificate and key are identical",
			data:    map[string][]byte{"tls.crt": certPEM, "tls.key": certPEM},
			wantErr: "certificate and key are identical",
		},
		{
			name:    "certificate is not a PEM",
			data:    map[string][]byte{"tls.crt": []byte("not a certificate"), "tls.key": keyPEM},
			wantErr: "tls.crt contains an invalid PEM",
		},
		{
			name:    "key does not match the certificate",
			data:    map[string][]byte{"tls.crt": certPEM, "tls.key": otherKey},
			wantErr: "tls.crt and tls.key do not match",
		},
	}

	for name, storage := range certificateStorages(t) {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				got, err := storage.NewCertificateData(testSecret(tt.data))
				require.ErrorContains(t, err, tt.wantErr)
				require.Nil(t, got)
			})
		}
	}
}

// TestNewCertificateDataDropsUnusableBundleMember checks that a stray or broken
// bundle member does not cost a tenant its certificate: it is left out, and the
// tls pair is written as usual.
func TestNewCertificateDataDropsUnusableBundleMember(t *testing.T) {
	certPEM, keyPEM := testCertPEMs(t, "tls.example.com")
	rsaCert, _ := testCertPEMs(t, "rsa.example.com")
	_, otherKey := testCertPEMs(t, "other.example.com")

	for name, storage := range certificateStorages(t) {
		t.Run(name, func(t *testing.T) {
			secret := testSecret(map[string][]byte{
				"tls.crt": certPEM, "tls.key": keyPEM,
				"rsa.crt": rsaCert, "rsa.key": otherKey, // does not match
			})

			secretKey := client.ObjectKey{Namespace: secret.Namespace, Name: secret.Name}
			got, err := storage.NewCertificateData(secret)
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, storage.CertPath(secretKey), got[0].Path)

			// The crt-list names the file that was written, and only that one.
			crtList := storage.NewCrtListData("listener1", map[client.ObjectKey]*corev1.Secret{secretKey: secret})
			require.Equal(t, []string{storage.CertPath(secretKey).FullPath()}, crtList.Content)
		})
	}
}

// TestCrtListListsExactlyTheFilesWritten is the regression test of the shared
// crt-list poisoning: the entries a crt-list holds must be files that exist on
// disk, whether the Secret carries one pair or several. A single entry naming an
// absent certificate makes haproxy -c refuse the configuration of every tenant.
func TestCrtListListsExactlyTheFilesWritten(t *testing.T) {
	tlsCert, tlsKey := testCertPEMs(t, "tls.example.com")
	rsaCert, rsaKey := testCertPEMs(t, "rsa.example.com")

	const listener = "listener1"
	secretKey := client.ObjectKey{Namespace: "namespace1", Name: "secret1"}
	secret := testSecret(map[string][]byte{
		"tls.crt": tlsCert, "tls.key": tlsKey,
		"rsa.crt": rsaCert, "rsa.key": rsaKey,
	})

	for name, storage := range certificateStorages(t) {
		t.Run(name, func(t *testing.T) {
			// The applier: certificate files first, then the crt-list.
			certData, err := storage.NewCertificateData(secret)
			require.NoError(t, err)
			for _, cert := range certData {
				require.NoError(t, storage.WriteOnDisk(cert))
			}
			crtList := storage.NewCrtListData(listener, map[client.ObjectKey]*corev1.Secret{secretKey: secret})
			require.NoError(t, storage.WriteCrtListOnDisk(crtList))

			entries := readCrtList(t, crtList.Path)
			require.Equal(t, []string{
				storage.CertPath(secretKey).FullPath(),
				storage.CertPath(secretKey).FullPath() + ".rsa",
			}, entries)
			for _, entry := range entries {
				require.FileExists(t, entry, "every crt-list entry must name a file that was written")
			}

			// The same Secret without its bundle member: the crt-list drops the entry.
			tlsOnly := testSecret(map[string][]byte{"tls.crt": tlsCert, "tls.key": tlsKey})
			crtList = storage.NewCrtListData(listener, map[client.ObjectKey]*corev1.Secret{secretKey: tlsOnly})
			require.NoError(t, storage.WriteCrtListOnDisk(crtList))

			entries = readCrtList(t, crtList.Path)
			require.Equal(t, []string{storage.CertPath(secretKey).FullPath()}, entries)
			for _, entry := range entries {
				require.FileExists(t, entry)
			}
		})
	}
}

// TestCrtListSkipsUnusableSecret checks that a Secret the certificate pass
// refuses is listed by no crt-list entry: an entry would name a file that is
// never written.
func TestCrtListSkipsUnusableSecret(t *testing.T) {
	certPEM, keyPEM := testCertPEMs(t, "tls.example.com")
	goodKey := client.ObjectKey{Namespace: "namespace1", Name: "goodsecret"}
	badKey := client.ObjectKey{Namespace: "namespace1", Name: "badsecret"}
	secrets := map[client.ObjectKey]*corev1.Secret{
		goodKey: {Namespace: goodKey.Namespace, Name: goodKey.Name, Data: map[string][]byte{
			"tls.crt": certPEM, "tls.key": keyPEM,
		}},
		// rsa.crt without rsa.key: the tls pair is missing, so nothing is written.
		badKey: {Namespace: badKey.Namespace, Name: badKey.Name, Data: map[string][]byte{
			"rsa.crt": certPEM,
		}},
	}

	for name, storage := range certificateStorages(t) {
		t.Run(name, func(t *testing.T) {
			crtList := storage.NewCrtListData("listener1", secrets)
			require.Equal(t, []string{storage.CertPath(goodKey).FullPath()}, crtList.Content)
		})
	}
}

func readCrtList(t *testing.T, path futils.FilePath) []string {
	t.Helper()

	content, err := os.ReadFile(path.FullPath())
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	slices.Sort(lines)
	return lines
}

// The applier writes certificates and crt-lists, then deletes the ones the
// configuration no longer declares. Both layouts must perform the full cycle.
func TestCertificateDiskLifecycle(t *testing.T) {
	tlsCert, tlsKey := testCertPEMs(t, "tls.example.com")
	rsaCert, rsaKey := testCertPEMs(t, "rsa.example.com")

	for name, storage := range certificateStorages(t) {
		t.Run(name, func(t *testing.T) {
			secretKey := client.ObjectKey{Namespace: "namespace1", Name: "secret1"}
			secret := testSecret(map[string][]byte{
				"tls.crt": tlsCert, "tls.key": tlsKey,
				"rsa.crt": rsaCert, "rsa.key": rsaKey,
			})

			certData, err := storage.NewCertificateData(secret)
			require.NoError(t, err)
			require.Len(t, certData, 2)
			for _, cert := range certData {
				require.NoError(t, storage.WriteOnDisk(cert))
				written, err := os.ReadFile(cert.Path.FullPath())
				require.NoError(t, err)
				require.Equal(t, cert.Data, written)
			}

			crtList := storage.NewCrtListData("listener1", map[client.ObjectKey]*corev1.Secret{secretKey: secret})
			require.NoError(t, storage.WriteCrtListOnDisk(crtList))
			require.Equal(t, []string{
				storage.CertPath(secretKey).FullPath(),
				storage.CertPath(secretKey).FullPath() + ".rsa",
			}, readCrtList(t, crtList.Path))

			require.NoError(t, storage.DeleteCrtListFromDisk(crtList))
			require.NoFileExists(t, crtList.Path.FullPath())
			require.NoError(t, storage.DeleteCrtListFromDisk(crtList), "deleting a missing crt-list is not an error")

			for _, cert := range certData {
				require.NoError(t, storage.DeleteFromDisk(cert))
				require.NoFileExists(t, cert.Path.FullPath())
				require.NoError(t, storage.DeleteFromDisk(cert), "deleting a missing cert is not an error")
			}

			require.NoError(t, storage.DeleteEmptyCertsDir())

			certsBaseDir, certListBaseDir := storage.CertPath(secretKey).Dir, crtList.Path.Dir
			if name == "default" {
				certsBaseDir = filepath.Dir(filepath.Dir(certsBaseDir))
			}
			require.DirExists(t, certsBaseDir, "the certificates base directory is shared and must survive")
			require.DirExists(t, certListBaseDir, "the crt-list base directory is shared and must survive")
		})
	}
}

// DeleteEmptyCertsDir prunes per-namespace directories only in the default
// layout; the flat layout has none and leaves the base directory untouched.
func TestDeleteEmptyCertsDir(t *testing.T) {
	for name, storage := range certificateStorages(t) {
		t.Run(name, func(t *testing.T) {
			secretKey := client.ObjectKey{Namespace: "namespace1", Name: "secret1"}
			certsBaseDir := storage.CertPath(secretKey).Dir
			if name == "default" {
				certsBaseDir = filepath.Dir(filepath.Dir(certsBaseDir))
			}

			emptyNamespaceDir := filepath.Join(certsBaseDir, "namespace1", "em")
			require.NoError(t, os.MkdirAll(emptyNamespaceDir, 0o755))
			require.NoError(t, os.MkdirAll(filepath.Join(certsBaseDir, "empty-ns"), 0o755))

			require.NoError(t, storage.DeleteEmptyCertsDir())

			switch name {
			case "default":
				require.NoDirExists(t, filepath.Join(certsBaseDir, "empty-ns"),
					"an empty namespace directory is pruned")
			case "flat":
				require.DirExists(t, filepath.Join(certsBaseDir, "empty-ns"),
					"the flat layout does not prune directories")
			}
		})
	}
}

// A new storage starts from empty base directories: stale files from a previous
// run must not be left behind, and the directories themselves must exist.
func TestCertificateStorageConstructorEmptiesDirs(t *testing.T) {
	for _, structureType := range []StructureType{StructureTypeCertDefault, StructureTypeCertFlat} {
		t.Run(string(structureType), func(t *testing.T) {
			baseDir := t.TempDir()
			certsDir := filepath.Join(baseDir, "certs")
			certListDir := filepath.Join(baseDir, "crt-lists")
			require.NoError(t, os.MkdirAll(certsDir, 0o755))
			require.NoError(t, os.MkdirAll(certListDir, 0o755))
			staleCert := filepath.Join(certsDir, "stale.pem")
			staleList := filepath.Join(certListDir, "stale.list")
			require.NoError(t, os.WriteFile(staleCert, []byte("stale"), 0o600))
			require.NoError(t, os.WriteFile(staleList, []byte("stale"), 0o600))

			_, err := NewCertificateStorage(testLogger(), structureType, testLinkID, certsDir, certListDir)
			require.NoError(t, err)

			require.DirExists(t, certsDir)
			require.DirExists(t, certListDir)
			require.NoFileExists(t, staleCert)
			require.NoFileExists(t, staleList)
		})
	}
}
