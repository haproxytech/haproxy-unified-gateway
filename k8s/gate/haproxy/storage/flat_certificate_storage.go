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
	return &cs, nil
}

func (f *FlatCertificateStorage) CertListPath(virtualListenerName string) futils.FilePath {
	return futils.FilePath{
		Dir:      f.CertListBaseDir,
		FileName: fmt.Sprintf("%s_%s.list", f.LinkID, virtualListenerName),
	}
}

//revive:disable:unused-receiver
func (f *FlatCertificateStorage) DeleteCrtListFromDisk(_ certificate.CrtListData) error {
	// todo vgr: from a design pov, we should implement this function. and let the caller "take of" calling this method
	// or not according to storeCertOnDisk flag. but for the moment is safer to test this storage to panic.
	panic("DeleteCrtListFromDisk is not supported for this storage type")
}

func (f *FlatCertificateStorage) NewCrtListData(virtualListenerName string, secrets map[client.ObjectKey]*v1.Secret) certificate.CrtListData {
	return newCrtListData(f, f.logger, virtualListenerName, secrets)
}

//revive:disable:unused-receiver
func (f *FlatCertificateStorage) WriteCrtListOnDisk(_ certificate.CrtListData) error {
	// todo vgr: from a design pov, we should implement this function. and let the caller "take of" calling this method
	// or not according to storeCertOnDisk flag. but for the moment is safer to test this storage to panic.
	panic("WriteCrtListOnDisk is not supported for this storage type")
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

//revive:disable:unused-receiver
func (f *FlatCertificateStorage) WriteOnDisk(_ certificate.CertificateData) error {
	// todo vgr: from a design pov, we should implement this function. and let the caller "take of" calling this method
	// or not according to storeCertOnDisk flag. but for the moment is safer to test this storage to panic.
	panic("WriteOnDisk is not supported for this storage type")
}

//revive:disable:unused-receiver
func (f *FlatCertificateStorage) DeleteFromDisk(_ certificate.CertificateData) error {
	// todo vgr: from a design pov, we should implement this function. and let the caller "take of" calling this method
	// or not according to storeCertOnDisk flag. but for the moment is safer to test this storage to panic.
	panic("DeleteFromDisk is not supported for this storage type")
}

//revive:disable:unused-receiver
func (f *FlatCertificateStorage) DeleteEmptyCertsDir() error {
	// todo vgr: from a design pov, we should implement this function. and let the caller "take of" calling this method
	// or not according to storeCertOnDisk flag. but for the moment is safer to test this storage to panic.
	panic("DeleteEmptyCertsDir is not supported for this storage type")
}
