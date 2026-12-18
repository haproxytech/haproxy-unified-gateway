// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func forbiddenContractImport(importPath string) bool {
	if strings.HasPrefix(importPath, modulePrefix+"hug/") {
		return true
	}
	for _, bad := range []string{
		modulePrefix + "k8s/gate/tree",
		modulePrefix + "k8s/gate/status",
		modulePrefix + "k8s/gate/handler",
		modulePrefix + "k8s/gate/store",
		modulePrefix + "k8s/gate/references",
		modulePrefix + "k8s/gate/controller",
		modulePrefix + "k8s/gate/events",
		modulePrefix + "k8s/gate/index",
	} {
		if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
			return true
		}
	}
	return false
}

// The contract package is a leaf shared by the tree and the diff contract: it
// must not import any other package of this module.
func TestContractPackageIsLeaf(t *testing.T) {
	root := repoRoot(t)
	dir := filepath.Join(root, "k8s", "gate", "haproxy", "contract")
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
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
			importPath, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasPrefix(importPath, modulePrefix) {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("%s:%d: contract package must stay a leaf, imports %s",
					rel, fset.Position(imp.Pos()).Line, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The diff contract must not reach into Gate state or applier packages, and no
// contract field or type alias may resolve to a type they declare.
func TestDiffContractDoesNotUseStateOrApplierTypes(t *testing.T) {
	root := repoRoot(t)
	dir := filepath.Join(root, "k8s", "gate", "haproxy", "diffs")
	structNames := map[string]bool{"HaproxyConfDiffs": true, "HaproxyConfResult": true}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range f.Imports {
			importPath, _ := strconv.Unquote(imp.Path.Value)
			if forbiddenContractImport(importPath) {
				t.Errorf("%s:%d: diff contract imports %s", rel, fset.Position(imp.Pos()).Line, importPath)
			}
		}

		fset = token.NewFileSet()
		full, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		aliases := map[string]string{}
		for _, imp := range full.Imports {
			importPath, _ := strconv.Unquote(imp.Path.Value)
			name := ""
			if imp.Name != nil {
				name = imp.Name.Name
			} else {
				name = importPath[strings.LastIndex(importPath, "/")+1:]
			}
			aliases[name] = importPath
		}
		checkExpr := func(where string, expr ast.Expr) {
			ast.Inspect(expr, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if importPath, ok := aliases[id.Name]; ok && forbiddenContractImport(importPath) {
					t.Errorf("%s: %s uses %s from forbidden package %s", fset.Position(sel.Pos()), where, sel.Sel.Name, importPath)
				}
				return true
			})
		}
		for _, decl := range full.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if st, ok := ts.Type.(*ast.StructType); ok && structNames[ts.Name.Name] {
					for _, field := range st.Fields.List {
						checkExpr("field "+ts.Name.Name+"."+fieldName(field), field.Type)
					}
					continue
				}
				checkExpr("type "+ts.Name.Name, ts.Type)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func fieldName(field *ast.Field) string {
	if len(field.Names) > 0 {
		return field.Names[0].Name
	}
	return "embed"
}
