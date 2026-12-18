// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package archtest

import (
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/internal/archdoc"
)

// apply-architecture.md is normative: its source map, identifiers, goroutines
// and channels must match the tree.
func TestApplyArchitectureDocumentIsCurrent(t *testing.T) {
	for _, problem := range archdoc.Check(repoRoot(t)) {
		t.Error(problem)
	}
}
