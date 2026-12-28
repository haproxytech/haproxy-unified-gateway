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
package storage

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/google/renameio/v2"
	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/metrics"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var (
	_ CrtListStorage     = &CertificateStorageDefault{}
	_ CrtListMaintenance = &CertificateStorageDefault{}
)

func (c *CertificateStorageDefault) CertListPath(virtualListenerName string) futils.FilePath {
	return futils.FilePath{
		Dir:      c.CertFilesBaseDir,
		FileName: fmt.Sprintf("%s_%s.list", c.LinkID, virtualListenerName),
	}
}

func (c *CertificateStorageDefault) NewCrtListData(virtualListenerName string, secrets map[client.ObjectKey]*v1.Secret) certificate.CrtListData {
	return newCrtListData(c, c.logger, virtualListenerName, secrets)
}

func newCrtListData(layout CertificateStorage, logger *slog.Logger, name string, secrets map[client.ObjectKey]*v1.Secret) certificate.CrtListData {
	paths := make([]string, 0, len(secrets))
	for key, secret := range secrets {
		entries, err := crtListEntries(logger, layout.CertPath(key), secret)
		if err != nil {
			logger.LogAttrs(context.Background(), slog.LevelError, "crt-list [discard][unusable secret]",
				logging.LogAttrVirtualListenerName(name), logging.LogAttrKey(key), logging.LogAttrError(err))
			continue
		}
		paths = append(paths, entries...)
	}
	slices.Sort(paths)
	return certificate.NewCrtListData(layout.CertListPath(name), paths)
}

// Never truncate the list used by the last commit. Reject incomplete input
// rather than silently delivering different lists to disk and the runtime.
func writeCrtList(path string, entries []string) error {
	if len(entries) == 0 {
		return fmt.Errorf("cannot write empty crt-list %s", path)
	}
	for _, entry := range entries {
		info, err := os.Stat(entry)
		if err != nil {
			return fmt.Errorf("checking certificate for crt-list %s: %w", path, err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("invalid certificate file %s for crt-list %s", entry, path)
		}
	}
	return renameio.WriteFile(path, []byte(strings.Join(entries, "\n")+"\n"), 0o644)
}

func (c *CertificateStorageDefault) WriteCrtListOnDisk(crtList certificate.CrtListData) error {
	return writeCrtListOnDisk(c.logger, crtList)
}

func (c *CertificateStorageDefault) DeleteCrtListFromDisk(crtListData certificate.CrtListData) error {
	return deleteCrtListFromDisk(c.logger, crtListData)
}

func writeCrtListOnDisk(logger *slog.Logger, crtList certificate.CrtListData) error {
	crtListFullPath := crtList.Path.FullPath()
	if err := writeCrtList(crtListFullPath, crtList.Content); err != nil {
		metrics.CrtListStorageOperations.WithLabelValues("write", "error").Inc()
		logger.LogAttrs(context.Background(), slog.LevelError, "crt-list [not written]",
			slog.String("crt-list", crtListFullPath), logging.LogAttrError(err))
		return err
	}

	metrics.CrtListStorageOperations.WithLabelValues("write", "ok").Inc()
	logger.LogAttrs(
		context.Background(), slog.LevelInfo, "crt-list [written]",
		slog.String("crt-list", crtListFullPath),
	)
	return nil
}

func deleteCrtListFromDisk(logger *slog.Logger, crtListData certificate.CrtListData) error {
	fullPath := crtListData.Path.FullPath()

	err := crtListData.Path.DeleteFromDisk()
	if err == nil {
		metrics.CrtListStorageOperations.WithLabelValues("delete", "ok").Inc()
		logger.LogAttrs(context.Background(), slog.LevelInfo, "crt-list [deleted]",
			slog.String("crt-list", fullPath))
		return nil
	}
	if os.IsNotExist(err) {
		return nil
	}

	metrics.CrtListStorageOperations.WithLabelValues("delete", "error").Inc()
	logger.LogAttrs(context.Background(), slog.LevelError, "crt-list [not deleted] from disk",
		slog.String("crt-list", fullPath),
		logging.LogAttrError(err))
	return err
}
