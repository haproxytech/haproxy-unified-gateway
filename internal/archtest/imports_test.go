// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}

const modulePrefix = "github.com/haproxytech/haproxy-unified-gateway/"

// GATE computes desired state only: it must never reach the HAProxy client,
// runtime socket, reload process or applier packages.
func TestGateDoesNotImportApplierPackages(t *testing.T) {
	root := repoRoot(t)
	forbidden := []string{
		modulePrefix + "hug/haproxy", // includes hug/haproxy/api, hug/haproxy/process
		modulePrefix + "hug/reload",
	}
	gateDir := filepath.Join(root, "k8s", "gate")
	err := filepath.WalkDir(gateDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range f.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s:%d: GATE package imports %s", rel, fset.Position(imp.Pos()).Line, importPath)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The apply queue merge/retry logic stays free of tree and status code; the
// diff payload types (diffs, structured) are its only Gate-side imports.
func TestApplyQueueDoesNotImportGatePackages(t *testing.T) {
	root := repoRoot(t)
	path := filepath.Join(root, "hug", "haproxy", "applyqueue.go")
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	forbidden := []string{
		modulePrefix + "k8s/gate/tree",
		modulePrefix + "k8s/gate/status",
		modulePrefix + "k8s/gate/handler",
		modulePrefix + "k8s/gate/store",
		modulePrefix + "k8s/gate/references",
	}
	for _, imp := range f.Imports {
		importPath := strings.Trim(imp.Path.Value, `"`)
		for _, bad := range forbidden {
			if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
				t.Errorf("hug/haproxy/applyqueue.go:%d: apply queue imports %s",
					fset.Position(imp.Pos()).Line, importPath)
			}
		}
	}
}

// The applier consumes the diff payload and result types only: it must not
// reach into the Gate tree, status, handler or store, or embedders such as
// an applier would have to compile Gate internals into their apply process.
func TestApplierDoesNotImportGateState(t *testing.T) {
	root := repoRoot(t)
	forbidden := []string{
		modulePrefix + "k8s/gate/tree",
		modulePrefix + "k8s/gate/status",
		modulePrefix + "k8s/gate/handler",
		modulePrefix + "k8s/gate/store",
		modulePrefix + "k8s/gate/references",
		modulePrefix + "k8s/gate/controller",
		modulePrefix + "k8s/gate/events",
		modulePrefix + "k8s/gate/index",
	}
	applierDir := filepath.Join(root, "hug", "haproxy")
	err := filepath.WalkDir(applierDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range f.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s:%d: applier imports Gate state package %s", rel, fset.Position(imp.Pos()).Line, importPath)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
