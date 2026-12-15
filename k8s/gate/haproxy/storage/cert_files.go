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
	"log/slog"

	futils "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/fileutils"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/certificate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// certFile returns the file one certificate pair occupies in a layout whose
// canonical certificate file is certPath: the canonical file for the tls pair,
// "<canonical>.<keytype>" for a bundle member.
//
// The name is built from FilePath.FileName, never from FilePath.FullPath():
// Dir is already part of the FilePath, so joining the full path again wrote the
// member below a duplicated directory tree, at a path no crt-list entry names.
func certFile(certPath futils.FilePath, keyType string) futils.FilePath {
	if keyType == certificate.KeyTypeTLS {
		return certPath
	}
	certPath.FileName += "." + keyType
	return certPath
}

// secretCertPairs reads the pairs of a Secret and reports the bundle members it
// has to leave out. Every path of a Secret is computed from this result, so a
// dropped member is neither written nor listed.
func secretCertPairs(logger *slog.Logger, secret *v1.Secret) (certificate.CertPairs, error) {
	pairs, err := certificate.SecretCertPairs(secret)
	for _, dropped := range pairs.Dropped {
		logger.LogAttrs(context.Background(), slog.LevelWarn, "Certificate [bundle member dropped]",
			logging.LogAttrKey(client.ObjectKey{Namespace: secret.Namespace, Name: secret.Name}),
			slog.String("key_type", dropped.KeyType),
			slog.String("reason", dropped.Reason))
	}
	return pairs, err
}

// newCertificateData is the certificate model of one Secret: one
// CertificateData per accepted pair, the canonical one first.
func newCertificateData(
	logger *slog.Logger, certPath futils.FilePath, secret *v1.Secret,
) ([]certificate.CertificateData, error) {
	pairs, err := secretCertPairs(logger, secret)
	if err != nil {
		return nil, err
	}

	certData := make([]certificate.CertificateData, 0, len(pairs.Accepted))
	for _, pair := range pairs.Accepted {
		certData = append(certData, certificate.NewCertificateData(
			certFile(certPath, pair.KeyType), certContent(pair.KeyPEM, pair.CertPEM),
		))
	}
	return certData, nil
}

// crtListEntries returns the crt-list entries one Secret owns: the files
// newCertificateData writes for it, and nothing else.
func crtListEntries(logger *slog.Logger, certPath futils.FilePath, secret *v1.Secret) ([]string, error) {
	pairs, err := secretCertPairs(logger, secret)
	if err != nil {
		return nil, err
	}

	entries := make([]string, 0, len(pairs.Accepted))
	for _, pair := range pairs.Accepted {
		entries = append(entries, certFile(certPath, pair.KeyType).FullPath())
	}
	return entries, nil
}
