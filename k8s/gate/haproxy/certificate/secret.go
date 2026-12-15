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

package certificate

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"

	v1 "k8s.io/api/core/v1"
)

// KeyTypeTLS is the canonical certificate pair of a Secret: tls.crt/tls.key.
// Additional bundle members cannot replace this mandatory pair.
const KeyTypeTLS = "tls"

// ExtraKeyTypes lists the optional bundle members in model order, after tls.
var ExtraKeyTypes = []string{"rsa", "ecdsa", "dsa"}

// errCertPairAbsent marks a key type the Secret does not carry at all.
var errCertPairAbsent = errors.New("certificate pair absent")

// CertPair holds a certificate and its matching private key.
type CertPair struct {
	KeyType string
	KeyPEM  []byte
	CertPEM []byte
}

// DroppedCertPair is a bundle member the Secret carries but cannot be used,
// with the reason. It is left out of the files and out of the crt-list.
type DroppedCertPair struct {
	KeyType string
	Reason  string
}

// CertPairs is the outcome of reading a Secret: the pairs to write, in write
// order (the tls pair first), and the bundle members left out.
type CertPairs struct {
	Accepted []CertPair
	Dropped  []DroppedCertPair
}

// SecretCertPairs splits a Secret into the certificate pairs it carries. Its
// single caller-visible rule is that the files written for a Secret and the
// crt-list entries that name them are both derived from the returned Accepted
// pairs, so the two can never disagree.
//
// The tls pair is mandatory: an error means the Secret cannot serve as a
// certificate at all, and nothing must be written for it. A bundle member is
// accepted only when both its .crt and .key are present and form a valid pair;
// a stray or broken one is reported in Dropped instead of failing the Secret,
// because it must not cost a tenant its certificate.
func SecretCertPairs(secret *v1.Secret) (CertPairs, error) {
	var pairs CertPairs
	if secret == nil {
		return pairs, errors.New("no Secret")
	}

	pair, err := secretCertPair(secret, KeyTypeTLS)
	if errors.Is(err, errCertPairAbsent) {
		return pairs, fmt.Errorf("%s.crt and %s.key must be provided together", KeyTypeTLS, KeyTypeTLS)
	}
	if err != nil {
		return pairs, err
	}
	pairs.Accepted = append(pairs.Accepted, pair)

	for _, keyType := range ExtraKeyTypes {
		pair, err := secretCertPair(secret, keyType)
		switch {
		case errors.Is(err, errCertPairAbsent):
			continue
		case err != nil:
			pairs.Dropped = append(pairs.Dropped, DroppedCertPair{KeyType: keyType, Reason: err.Error()})
		default:
			pairs.Accepted = append(pairs.Accepted, pair)
		}
	}

	return pairs, nil
}

// secretCertPair reads and validates the pair of one key type.
func secretCertPair(secret *v1.Secret, keyType string) (CertPair, error) {
	keyPEM, keyOk := secret.Data[keyType+".key"]
	certPEM, certOk := secret.Data[keyType+".crt"]
	if !keyOk && !certOk {
		return CertPair{}, errCertPairAbsent
	}
	if !keyOk || !certOk {
		return CertPair{}, fmt.Errorf("%s.crt and %s.key must be provided together", keyType, keyType)
	}
	// Reported before the PEM check: an identical copy is the common mistake,
	// and tls.X509KeyPair would only say the certificate does not parse.
	if bytes.Equal(certPEM, keyPEM) {
		return CertPair{}, errors.New("certificate and key are identical")
	}
	if block, _ := pem.Decode(certPEM); block == nil {
		return CertPair{}, fmt.Errorf("%s.crt contains an invalid PEM", keyType)
	}
	if block, _ := pem.Decode(keyPEM); block == nil {
		return CertPair{}, fmt.Errorf("%s.key contains an invalid PEM", keyType)
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return CertPair{}, fmt.Errorf("%s.crt and %s.key do not match: %w", keyType, keyType, err)
	}
	return CertPair{KeyType: keyType, KeyPEM: keyPEM, CertPEM: certPEM}, nil
}
