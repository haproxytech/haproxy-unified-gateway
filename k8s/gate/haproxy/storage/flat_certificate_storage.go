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
	"context"
	"fmt"
	"log/slog"

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	_ CertificateStorage     = &FlatCertificateStorage{}
	_ CertificateMaintenance = &FlatCertificateStorage{}
)

// FlatCertificateStorage stores certificates and crt-list files in flat directories using link-scoped file names.
// cert lists are stored under CertListBaseDir/<linkID>_virtualListenerName.
// certs are stored under CertsBaseDir/<LinkI>_<secretKey.Namespace>_<secretKey.Name>
type FlatCertificateStorage struct {
	logger *slog.Logger

	// CertsBaseDir the base directory to store certificates
	CertsBaseDir string

	// CertListBaseDir is the base directory where crt-list files are stored
	CertListBaseDir string

	LinkID string
}

// NewFlatCertificateStorage creates a new FlatCertificateStorage instance.
// it returns no error.
func NewFlatCertificateStorage(certsBaseDir string, certFileBaseDir string, logger *slog.Logger, linkID string) (CertificateStorageAll, error) {
	cs := FlatCertificateStorage{
		CertsBaseDir:    certsBaseDir,
		CertListBaseDir: certFileBaseDir,
		logger:          logger,
		LinkID:          linkID,
	}
	emptyDir(logger, certsBaseDir)
	emptyDir(logger, certFileBaseDir)
	return &cs, nil
}

func (f *FlatCertificateStorage) CertListPath(virtualListenerName string) futils.FilePath {
	return futils.FilePath{
		Dir:      f.CertListBaseDir,
		FileName: fmt.Sprintf("%s_%s.list", f.LinkID, virtualListenerName),
	}
}

func (f *FlatCertificateStorage) DeleteCrtListFromDisk(crtListData certificate.CrtListData) error {
	return deleteCrtListFromDisk(f.logger, crtListData)
}

func (f *FlatCertificateStorage) NewCrtListData(virtualListenerName string, secrets map[client.ObjectKey]*v1.Secret) certificate.CrtListData {
	return newCrtListData(f, f.logger, virtualListenerName, secrets)
}

func (f *FlatCertificateStorage) WriteCrtListOnDisk(crtList certificate.CrtListData) error {
	return writeCrtListOnDisk(f.logger, crtList)
}

func (f *FlatCertificateStorage) CertPath(secretKey client.ObjectKey) futils.FilePath {
	return futils.FilePath{
		Dir:      f.CertsBaseDir,
		FileName: fmt.Sprintf("%s_%s_%s.pem", f.LinkID, secretKey.Namespace, secretKey.Name),
	}
}

func (f *FlatCertificateStorage) NewCertificateData(secret *v1.Secret) ([]certificate.CertificateData, error) {
	secretNsName := types.NamespacedName{Name: secret.Name, Namespace: secret.Namespace}
	certData, err := newCertificateData(f.logger, f.CertPath(secretNsName), secret)
	if err != nil {
		f.logger.LogAttrs(
			context.Background(), slog.LevelError, "Certificate [new]",
			logging.LogAttrKey(secretNsName),
			logging.LogAttrError(err),
		)
		return nil, err
	}
	return certData, nil
}

func (f *FlatCertificateStorage) WriteOnDisk(certData certificate.CertificateData) error {
	return writeCertOnDisk(f.logger, certData)
}

func (f *FlatCertificateStorage) DeleteFromDisk(certData certificate.CertificateData) error {
	// Every file of the flat layout lives in the shared base directory: remove
	// the file only, never the directory holding the other certificates.
	return deleteCertFromDisk(f.logger, certData)
}

// DeleteEmptyCertsDir does nothing for the flat layout: certificates live
// directly in CertsBaseDir, so there is no per-namespace subdirectory to prune.
func (*FlatCertificateStorage) DeleteEmptyCertsDir() error {
	return nil
}
