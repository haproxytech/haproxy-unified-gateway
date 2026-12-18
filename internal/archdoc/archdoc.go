// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package archdoc checks documentation/apply-architecture.md against the tree:
// source-map paths exist, backticked identifiers resolve, and every goroutine
// and channel in the apply path is documented.
package archdoc

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	backtickRe = regexp.MustCompile("`([^`]+)`")
	identToken = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$`)
	docPath    = "documentation/apply-architecture.md"
	applyDirs  = []string{"hug/haproxy", "k8s/gate/handler", "k8s/gate/status"}
	skipDirs   = setOf(".git .test .superpowers vendor node_modules")
	goKeywords = setOf("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var")
	goBuiltins = setOf(
		"any append bool byte cap clear close comparable complex complex64 complex128 copy delete error",
		"false float32 float64 imag int int8 int16 int32 int64 len make max min new nil panic print println real recover rune string true uint uint8 uint16 uint32 uint64 uintptr")
	stdPkgs = setOf("time fmt slog strings context os errors slices maps sync atomic filepath runtime reflect sort bytes strconv")
	ignored = setOf("Done Lock Unlock RLock RUnlock Stop Close Error Warn Info Debug LogAttrs")
)

func setOf(parts ...string) map[string]bool {
	set := map[string]bool{}
	for _, words := range parts {
		for word := range strings.FieldsSeq(words) {
			set[word] = true
		}
	}
	return set
}

// Check returns one message per violation; an empty slice means the document
// and the tree agree.
func Check(root string) []string {
	var problems []string
	raw, err := os.ReadFile(filepath.Join(root, docPath))
	if err != nil {
		return []string{fmt.Sprintf("read %s: %v", docPath, err)}
	}
	doc := stripFences(string(raw))

	problems = append(problems, checkSourceMap(root, doc)...)
	problems = append(problems, checkBacktickedIdentifiers(root, doc)...)
	problems = append(problems, checkChannelsAndGoroutines(root, doc)...)
	problems = append(problems, checkContractFields(root, doc)...)
	problems = append(problems, checkJobDoc(root)...)
	return problems
}

// checkContractFields enforces that the Gate/applier contract is spelled out
// in the document: the generated contract section must match the Go doc of the
// diff/result payload structs, and every queue state field of the applier loop
// must be described in the architecture document.
func checkContractFields(root, doc string) []string {
	var problems []string
	problems = append(problems, checkContract(root, doc)...)

	fset := token.NewFileSet()
	queuePath := filepath.Join(root, "hug", "haproxy", "applyqueue.go")
	queueFile, err := parser.ParseFile(fset, queuePath, nil, parser.SkipObjectResolution)
	if err != nil {
		return append(problems, fmt.Sprintf("parse %s: %v", queuePath, err))
	}
	problems = append(problems, checkQueueStateFields(fset, queueFile, doc)...)
	return problems
}

func checkQueueStateFields(fset *token.FileSet, file *ast.File, doc string) []string {
	var problems []string
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || ts.Name.Name != "applyLoop" {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, field := range st.Fields.List {
				if !isQueueStateType(field.Type) {
					continue
				}
				for _, fieldName := range field.Names {
					if wordInDoc(doc, fieldName.Name) {
						continue
					}
					problems = append(problems, fmt.Sprintf(
						"%s: queue state field %s is not documented in %s",
						fset.Position(fieldName.Pos()), fieldName.Name, docPath))
				}
			}
		}
	}
	return problems
}

// isQueueStateType reports whether a field holds a queue state: a set pointer
// or a state timestamp. Bookkeeping fields (functions, counters, mutex) are not
// part of the documented state machine.
func isQueueStateType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.StarExpr:
		sel, ok := t.X.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "HaproxyConfDiffs"
	case *ast.SelectorExpr:
		id, ok := t.X.(*ast.Ident)
		return ok && id.Name == "time" && t.Sel.Name == "Time"
	}
	return false
}

// stripFences removes fenced code blocks so the diagram and code snippets are
// not mistaken for prose references.
func stripFences(doc string) string {
	var b strings.Builder
	inFence := false
	for line := range strings.SplitSeq(doc, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if !inFence {
			_, _ = b.WriteString(line + "\n")
		}
	}
	return b.String()
}

func checkSourceMap(root, doc string) []string {
	var problems []string
	idx := strings.Index(doc, "## Source map")
	if idx < 0 {
		return []string{docPath + ": missing '## Source map' section"}
	}
	for _, m := range backtickRe.FindAllStringSubmatch(doc[idx:], -1) {
		entry := m[1]
		if !strings.Contains(entry, "/") && !strings.Contains(entry, ".go") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, entry)); err != nil {
			problems = append(problems, fmt.Sprintf("%s: source-map path %q does not exist", docPath, entry))
		}
	}
	return problems
}

func collectIdentifiers(root string) (map[string]bool, error) {
	idents := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				idents[id.Name] = true
			}
			return true
		})
		return nil
	})
	return idents, err
}

func checkBacktickedIdentifiers(root, doc string) []string {
	idents, err := collectIdentifiers(root)
	if err != nil {
		return []string{fmt.Sprintf("scan identifiers: %v", err)}
	}
	var problems []string
	for _, m := range backtickRe.FindAllStringSubmatch(doc, -1) {
		tok := m[1]
		if i := strings.IndexByte(tok, '('); i >= 0 {
			tok = tok[:i]
		}
		if !identToken.MatchString(tok) || strings.HasSuffix(tok, ".go") || strings.Contains(tok, "/") {
			continue
		}
		if !strings.ContainsAny(tok, "ABCDEFGHIJKLMNOPQRSTUVWXYZ.") {
			continue
		}
		for part := range strings.SplitSeq(tok, ".") {
			if goKeywords[part] || goBuiltins[part] {
				continue
			}
			if !idents[part] {
				problems = append(problems,
					fmt.Sprintf("%s: backticked identifier %q does not resolve (%q not found in the tree)", docPath, m[1], part))
			}
		}
	}
	return problems
}

func wordInDoc(doc, name string) bool {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(doc)
}

func checkChannelsAndGoroutines(root, doc string) []string {
	var problems []string
	for _, dir := range applyDirs {
		problems = append(problems, checkDir(root, dir, doc)...)
	}
	return problems
}

func checkDir(root, dir, doc string) []string {
	absDir := filepath.Join(root, dir)
	entries, err := os.ReadDir(absDir)
	if err != nil {
		return []string{fmt.Sprintf("read %s: %v", dir, err)}
	}
	var problems []string
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(absDir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			problems = append(problems, fmt.Sprintf("parse %s: %v", filepath.Join(dir, name), err))
			continue
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			problems = append(problems, checkFunc(fset, fd, doc)...)
		}
	}
	return problems
}

func checkFunc(fset *token.FileSet, fd *ast.FuncDecl, doc string) []string {
	var problems []string
	var stack []ast.Node
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		var parent ast.Node
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		stack = append(stack, n)
		problems = append(problems, checkNode(fset, fd.Name.Name, n, parent, doc)...)
		return true
	})
	return problems
}

func checkNode(fset *token.FileSet, enclosing string, n, parent ast.Node, doc string) []string {
	switch node := n.(type) {
	case *ast.CallExpr:
		if isMakeChan(node) {
			if chName := channelName(node, parent); chName != "" && !wordInDoc(doc, chName) {
				return []string{fmt.Sprintf("%s: channel %q is not documented in %s",
					fset.Position(node.Pos()), chName, docPath)}
			}
		}
		if isGoCall(node) {
			target := goroutineTarget(node.Args[0].(*ast.FuncLit), enclosing)
			if target != "" && !wordInDoc(doc, target) {
				return []string{fmt.Sprintf("%s: goroutine %q is not documented in %s",
					fset.Position(node.Pos()), target, docPath)}
			}
		}
	case *ast.GoStmt:
		target := ""
		switch fun := node.Call.Fun.(type) {
		case *ast.FuncLit:
			target = goroutineTarget(fun, enclosing)
		case *ast.SelectorExpr:
			target = fun.Sel.Name
		case *ast.Ident:
			target = fun.Name
		}
		if target != "" && !wordInDoc(doc, target) {
			return []string{fmt.Sprintf("%s: goroutine %q is not documented in %s",
				fset.Position(node.Pos()), target, docPath)}
		}
	}
	return nil
}

func isMakeChan(call *ast.CallExpr) bool {
	if len(call.Args) == 0 {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != "make" {
		return false
	}
	_, ok = call.Args[0].(*ast.ChanType)
	return ok
}

func isGoCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Go" || len(call.Args) != 1 {
		return false
	}
	_, ok = call.Args[0].(*ast.FuncLit)
	return ok
}

// channelName recovers the variable or field a make(chan ...) is assigned to
// from its enclosing expression.
func channelName(_ *ast.CallExpr, parent ast.Node) string {
	switch p := parent.(type) {
	case *ast.AssignStmt:
		if len(p.Lhs) > 0 {
			if id, ok := p.Lhs[0].(*ast.Ident); ok {
				return id.Name
			}
		}
	case *ast.KeyValueExpr:
		if id, ok := p.Key.(*ast.Ident); ok {
			return id.Name
		}
	case *ast.ValueSpec:
		if len(p.Names) > 0 {
			return p.Names[0].Name
		}
	}
	return ""
}

// goroutineTarget names what a goroutine runs: the first meaningful selector
// call in the literal, or the enclosing function when the literal only loops
// over channels.
func goroutineTarget(body *ast.FuncLit, enclosing string) string {
	if body == nil {
		return enclosing
	}
	target := ""
	ast.Inspect(body.Body, func(n ast.Node) bool {
		if target != "" {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			if ignored[fun.Sel.Name] {
				return true
			}
			if id, ok := fun.X.(*ast.Ident); ok && stdPkgs[id.Name] {
				return true
			}
			target = fun.Sel.Name
		case *ast.Ident:
			// An identifier call is usually a status write closure; the
			// enclosing function (Start) identifies the worker.
			if !goBuiltins[fun.Name] {
				return true
			}
		}
		return true
	})
	if target == "" {
		return enclosing
	}
	return target
}
