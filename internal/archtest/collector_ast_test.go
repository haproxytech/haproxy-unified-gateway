// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"testing"
)

// The result collector may only receive, queue under the mutex and ring the
// doorbell. Any reference to tree, status or builder state from it would let
// an off-batch goroutine touch the GateTree.
func TestCollectorCallsOnlyQueueOperations(t *testing.T) {
	path := filepath.Join(repoRoot(t), "k8s", "gate", "handler", "batch.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	var fn *ast.FuncDecl
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "collectApplyResults" || fd.Recv == nil {
			continue
		}
		recv := fd.Recv.List[0].Type
		star, ok := recv.(*ast.StarExpr)
		if !ok {
			continue
		}
		if id, ok := star.X.(*ast.Ident); ok && id.Name == "eventHandlerImpl" {
			fn = fd
			break
		}
	}
	if fn == nil {
		t.Fatal("collectApplyResults not found in k8s/gate/handler/batch.go; update the architecture test if it moved")
	}

	allowedSelectors := []string{
		"Done", "config", "ApplyResultChannel",
		"resultsMu", "Lock", "Unlock", "pendingResults", "resultsReady",
	}
	allowedCalls := []string{"append"}

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			if !slices.Contains(allowedSelectors, node.Sel.Name) {
				pos := fset.Position(node.Pos())
				t.Errorf("%s: collectApplyResults references %q; the collector may only queue results", pos, node.Sel.Name)
			}
		case *ast.CallExpr:
			if ident, ok := node.Fun.(*ast.Ident); ok && !slices.Contains(allowedCalls, ident.Name) {
				pos := fset.Position(node.Pos())
				t.Errorf("%s: collectApplyResults calls %q; the collector may only queue results", pos, ident.Name)
			}
		}
		return true
	})
}
