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

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/metrics"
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

func (c *CertificateStorageDefault) NewCrtListData(virtualListenerName string, secretKeys map[client.ObjectKey]struct{}) certificate.CrtListData {
	certFullPaths := make([]string, 0, len(secretKeys))
	for secretKey := range secretKeys {
		certFullPaths = append(certFullPaths, c.CertPath(secretKey).FullPath())
	}
	slices.Sort(certFullPaths)
	crtListPath := c.CertListPath(virtualListenerName)
	return certificate.NewCrtListData(crtListPath, certFullPaths)
}

func (c *CertificateStorageDefault) WriteCrtListOnDisk(crtList certificate.CrtListData) error {
	crtListFullPath := crtList.Path.FullPath()

	// SORT them
	slices.Sort(crtList.Content)
	// Now write sorted paths
	var builder strings.Builder
	for _, crtFullPath := range crtList.Content {
		builder.WriteString(crtFullPath)
		builder.WriteString("\n")
	}

	// Create or open the file for writing.
	file, err := os.Create(crtListFullPath)
	if err != nil {
		metrics.CrtListStorageOperations.WithLabelValues("write", "error").Inc()
		c.logger.LogAttrs(
			context.Background(), slog.LevelError, "crt-list [not written]",
			slog.String("crt-list", crtListFullPath),
		)
		return err
	}
	// Use a defer statement to ensure the file is closed at the end of the function.
	defer file.Close()

	// Write the entire string from the builder to the file in a single operation.
	_, err = file.WriteString(builder.String())
	if err != nil {
		metrics.CrtListStorageOperations.WithLabelValues("write", "error").Inc()
		c.logger.LogAttrs(
			context.Background(), slog.LevelError, "crt-list [not written]",
			slog.String("crt-list", crtListFullPath),
		)
		return err
	}

	metrics.CrtListStorageOperations.WithLabelValues("write", "ok").Inc()
	c.logger.LogAttrs(
		context.Background(), slog.LevelInfo, "crt-list [written]",
		slog.String("crt-list", crtListFullPath),
	)
	return nil
}

func (c *CertificateStorageDefault) DeleteCrtListFromDisk(crtListData certificate.CrtListData) error {
	crtListFilePath := crtListData.Path
	fullPath := crtListFilePath.FullPath()

	err := crtListFilePath.DeleteFromDisk()
	if err == nil {
		metrics.CrtListStorageOperations.WithLabelValues("delete", "ok").Inc()
		c.logger.LogAttrs(context.Background(), slog.LevelInfo, "crt-list [deleted]",
			slog.String("crt-list", fullPath))
		return nil
	}
	if os.IsNotExist(err) {
		return nil
	}

	metrics.CrtListStorageOperations.WithLabelValues("delete", "error").Inc()
	c.logger.LogAttrs(context.Background(), slog.LevelError, "crt-list [not deleted] from disk",
		slog.String("crt-list", fullPath),
		logging.LogAttrError(err))
	return err
}
