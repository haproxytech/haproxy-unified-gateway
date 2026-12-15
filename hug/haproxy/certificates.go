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

package haproxy

import (
	"context"
	"log/slog"
	"strings"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/metrics"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
)

// certRuntimeOps is the slice of the runtime client the certificate commands
// need. The real client satisfies it; a test provides a fake.
type certRuntimeOps interface {
	NewCertEntry(name string) error
	SetCertEntry(name, content string) error
	CommitCertEntry(name string) error
	AbortCertEntry(name string) error
	DeleteCertEntry(name string) error
	ShowCrtListEntries(crtList string) (models.SslCrtListEntries, error)
	AddCrtListEntry(crtList string, entry models.SslCrtListEntry) error
	DeleteCrtListEntry(crtList, certFile string, lineNumber *int64) error
}

// applyCertificatesOnDisk writes the certificates and crt-lists this set creates
// or updates. It runs before the commit: a committed configuration must never
// reference a file that is absent.
func (h *AppManagerImpl) applyCertificatesOnDisk(d diffs.HaproxyConfDiffs) error {
	if !h.params.StoreCertificateOnDisk {
		return nil
	}
	var errs utils.Errors
	for _, cert := range d.Created.Certs {
		errs.Add(h.certStorage.WriteOnDisk(cert))
	}
	for _, cert := range d.Updated.Certs {
		errs.Add(h.certStorage.WriteOnDisk(cert))
	}
	// A partial list would disagree with the runtime diff. Let the apply queue
	// retry the set before publishing any lists or removing old certificates.
	if err := errs.Result(); err != nil {
		return err
	}
	for _, crtList := range d.Created.CrtLists {
		errs.Add(h.certStorage.WriteCrtListOnDisk(crtList))
	}
	for _, crtList := range d.Updated.CrtLists {
		errs.Add(h.certStorage.WriteCrtListOnDisk(crtList))
	}
	return errs.Result()
}

// deleteCertificatesOnDisk removes the files of the certificates and crt-lists
// the commit no longer declares, and the directories left empty.
func (h *AppManagerImpl) deleteCertificatesOnDisk(d diffs.HaproxyConfDiffs) error {
	if !h.params.StoreCertificateOnDisk {
		return nil
	}
	var errs utils.Errors
	for _, cert := range d.Deleted.Certs {
		errs.Add(h.certStorage.DeleteFromDisk(cert))
	}
	for _, crtList := range d.Deleted.CrtLists {
		errs.Add(h.certStorage.DeleteCrtListFromDisk(crtList))
	}
	errs.Add(h.certStorage.DeleteEmptyCertsDir())
	return errs.Result()
}

// applyCertificatesToRuntime pushes the certificate and crt-list changes through
// the runtime socket. A crt-list cannot be created or deleted dynamically, and
// any runtime failure is recoverable by the reload the file already makes
// possible: neither fails the attempt.
func (h *AppManagerImpl) applyCertificatesToRuntime(d diffs.HaproxyConfDiffs) error {
	if !h.params.RuntimeUpdateHaproxy {
		return nil
	}

	if len(d.Created.CrtLists) > 0 {
		h.reload.SetReload("crt-lists are created %s", crtListNames(d.Created.CrtLists))
	}
	if len(d.Deleted.CrtLists) > 0 {
		h.reload.SetReload("crt-lists are deleted %s", crtListNames(d.Deleted.CrtLists))
	}
	if h.reload.NeedReload() {
		return nil
	}

	var errs utils.Errors
	for _, cert := range d.Created.Certs {
		if err := h.runtimeCreateCert(cert); err != nil {
			metrics.CertRuntimeOperations.WithLabelValues("create", "error").Inc()
			h.reload.SetReload("runtime cert create failed")
			errs.Add(err)
			continue
		}
		metrics.CertRuntimeOperations.WithLabelValues("create", "ok").Inc()
	}
	for _, cert := range d.Updated.Certs {
		if err := h.runtimeUpdateCert(cert); err != nil {
			metrics.CertRuntimeOperations.WithLabelValues("update", "error").Inc()
			h.reload.SetReload("runtime cert update failed")
			errs.Add(err)
			continue
		}
		metrics.CertRuntimeOperations.WithLabelValues("update", "ok").Inc()
	}

	// Crt-list updates must precede cert deletion: a cert still used by a
	// crt-list cannot be removed.
	for _, crtList := range d.Updated.CrtLists {
		if err := h.runtimeUpdateCrtList(crtList); err != nil {
			metrics.CertRuntimeOperations.WithLabelValues("crtlist_update", "error").Inc()
			h.reload.SetReload("runtime crt-list failed")
			errs.Add(err)
			continue
		}
		metrics.CertRuntimeOperations.WithLabelValues("crtlist_update", "ok").Inc()
	}
	for _, cert := range d.Deleted.Certs {
		if err := h.runtimeDeleteCert(cert); err != nil {
			metrics.CertRuntimeOperations.WithLabelValues("delete", "error").Inc()
			h.reload.SetReload("runtime cert delete failed")
			errs.Add(err)
			continue
		}
		metrics.CertRuntimeOperations.WithLabelValues("delete", "ok").Inc()
	}

	return errs.Result()
}

func crtListNames(crtLists map[string]certificate.CrtListData) string {
	names := make([]string, 0, len(crtLists))
	for name := range crtLists {
		names = append(names, name)
	}
	return strings.Join(names, ",")
}

func (h *AppManagerImpl) runtimeCreateCert(cert certificate.CertificateData) error {
	// Only one certificate transaction is possible at a time in HAProxy.
	h.certMu.Lock()
	defer h.certMu.Unlock()

	runtimeClient := h.certRuntime
	certName := cert.Path.FullPath()

	if err := runtimeClient.NewCertEntry(certName); err != nil {
		return err
	}
	h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `new ssl cert`", slog.String("cert", certName))

	if err := runtimeClient.SetCertEntry(certName, string(cert.Data)); err != nil {
		return err
	}
	h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `set ssl cert`", slog.String("cert", certName))

	if err := runtimeClient.CommitCertEntry(certName); err != nil {
		if errAbort := runtimeClient.AbortCertEntry(certName); errAbort != nil {
			h.logger.LogAttrs(context.Background(), slog.LevelError, "failed to abort transaction", logging.LogAttrError(errAbort))
		}
		return err
	}
	h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `commit ssl cert`", slog.String("cert", certName))

	return nil
}

func (h *AppManagerImpl) runtimeUpdateCert(cert certificate.CertificateData) error {
	h.certMu.Lock()
	defer h.certMu.Unlock()

	runtimeClient := h.certRuntime
	certName := cert.Path.FullPath()

	if err := runtimeClient.SetCertEntry(certName, string(cert.Data)); err != nil {
		return err
	}
	h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `set ssl cert`", slog.String("cert", certName))

	if err := runtimeClient.CommitCertEntry(certName); err != nil {
		if errAbort := runtimeClient.AbortCertEntry(certName); errAbort != nil {
			h.logger.LogAttrs(context.Background(), slog.LevelError, "failed to abort transaction", logging.LogAttrError(errAbort))
		}
		return err
	}
	h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `commit ssl cert`", slog.String("cert", certName))

	return nil
}

func (h *AppManagerImpl) runtimeDeleteCert(cert certificate.CertificateData) error {
	h.certMu.Lock()
	defer h.certMu.Unlock()

	certName := cert.Path.FullPath()
	if err := h.certRuntime.DeleteCertEntry(certName); err != nil {
		return err
	}
	h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `del ssl cert`", slog.String("cert", certName))

	return nil
}

func (h *AppManagerImpl) runtimeUpdateCrtList(crtList certificate.CrtListData) error {
	h.certMu.Lock()
	defer h.certMu.Unlock()

	runtimeClient := h.certRuntime
	crtListEntries, err := runtimeClient.ShowCrtListEntries(crtList.Path.FullPath())
	if err != nil {
		return err
	}

	currentCerts := make(map[string]struct{})
	for _, crtListEntry := range crtListEntries {
		currentCerts[crtListEntry.File] = struct{}{}
	}
	newContent := make(map[string]struct{})
	for _, cert := range crtList.Content {
		newContent[cert] = struct{}{}
	}

	for cert := range utils.SetDifference(newContent, currentCerts) {
		if err := runtimeClient.AddCrtListEntry(crtList.Path.FullPath(), models.SslCrtListEntry{File: cert}); err != nil {
			return err
		}
		h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `add ssl crt-list`",
			slog.String("crt-list", crtList.Path.FullPath()), slog.String("cert", cert))
	}
	for cert := range utils.SetDifference(currentCerts, newContent) {
		if err := runtimeClient.DeleteCrtListEntry(crtList.Path.FullPath(), cert, nil); err != nil {
			return err
		}
		h.logger.LogAttrs(context.Background(), slog.LevelDebug, "ok: `del ssl crt-list`",
			slog.String("crt-list", crtList.Path.FullPath()), slog.String("cert", cert))
	}
	return nil
}
