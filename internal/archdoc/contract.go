// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package archdoc

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
)

const (
	contractBegin = "<!-- BEGIN GENERATED: Gate/applier contract -->"
	contractEnd   = "<!-- END GENERATED: Gate/applier contract -->"
)

// contractStructs lists the payload structs whose Go doc comments are rendered
// into the architecture document, in document order.
var contractStructs = []string{"HaproxyConfDiffs", "HaproxyConfResult"}

// GenerateContract renders the Gate/applier contract section from the Go doc
// comments of the structs in k8s/gate/haproxy/diffs. Every exported field must
// carry a doc comment; a field without one is reported as a problem.
func GenerateContract(root string) (string, []string) {
	var problems []string
	path := filepath.Join(root, "k8s", "gate", "haproxy", "diffs", "diffs.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return "", []string{fmt.Sprintf("parse %s: %v", path, err)}
	}
	structs := map[string]*ast.StructType{}
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				structs[ts.Name.Name] = st
			}
		}
	}

	var b strings.Builder
	for _, name := range contractStructs {
		st, ok := structs[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: contract struct %s not found", path, name))
			continue
		}
		_, _ = fmt.Fprintf(&b, "### `%s`\n\n", name)
		for _, field := range st.Fields.List {
			for _, fieldName := range field.Names {
				if !fieldName.IsExported() {
					continue
				}
				doc := commentText(field.Doc)
				if doc == "" {
					doc = commentText(field.Comment)
				}
				if doc == "" {
					problems = append(problems, fmt.Sprintf(
						"%s: field %s.%s has no Go doc comment", fset.Position(fieldName.Pos()), name, fieldName.Name))
					continue
				}
				_, _ = fmt.Fprintf(&b, "- `%s` (`%s`): %s\n", fieldName.Name, types.ExprString(field.Type), doc)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), problems
}

func commentText(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	return strings.Join(strings.Fields(cg.Text()), " ")
}

// replaceGenerated swaps the text between the markers for body.
func replaceGenerated(doc, beginMarker, endMarker, body string) (string, error) {
	begin := strings.Index(doc, beginMarker)
	if begin < 0 {
		return "", fmt.Errorf("missing marker %q", beginMarker)
	}
	afterBegin := begin + len(beginMarker)
	endRel := strings.Index(doc[afterBegin:], endMarker)
	if endRel < 0 {
		return "", fmt.Errorf("missing marker %q", endMarker)
	}
	end := afterBegin + endRel
	return doc[:afterBegin] + "\n\n" + body + "\n\n" + doc[end:], nil
}

func generatedBody(doc, beginMarker, endMarker string) (string, error) {
	begin := strings.Index(doc, beginMarker)
	if begin < 0 {
		return "", fmt.Errorf("missing marker %q", beginMarker)
	}
	afterBegin := begin + len(beginMarker)
	endRel := strings.Index(doc[afterBegin:], endMarker)
	if endRel < 0 {
		return "", fmt.Errorf("missing marker %q", endMarker)
	}
	return strings.TrimSpace(doc[afterBegin : afterBegin+endRel]), nil
}

// checkContract verifies the document's contract section matches the Go doc.
func checkContract(root, doc string) []string {
	body, problems := GenerateContract(root)
	if len(problems) > 0 {
		return problems
	}
	current, err := generatedBody(doc, contractBegin, contractEnd)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", docPath, err)}
	}
	if current != body {
		return []string{fmt.Sprintf(
			"%s: Gate/applier contract section is out of date; run `task generate-arch-doc`", docPath)}
	}
	return nil
}

func syncGeneratedSection(root, path, beginMarker, endMarker string, generate func(string) (string, []string), write bool) []string {
	raw, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return []string{fmt.Sprintf("read %s: %v", path, err)}
	}
	body, problems := generate(root)
	if len(problems) > 0 {
		return problems
	}
	updated, err := replaceGenerated(string(raw), beginMarker, endMarker, body)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", path, err)}
	}
	if updated == string(raw) {
		return nil
	}
	if write {
		if err := os.WriteFile(filepath.Join(root, path), []byte(updated), 0o644); err != nil {
			return []string{fmt.Sprintf("write %s: %v", path, err)}
		}
		return nil
	}
	return []string{fmt.Sprintf("%s: generated section is out of date; run `task generate-arch-doc`", path)}
}

// SyncContract regenerates the contract section in documentation/apply-architecture.md.
// With write false it reports staleness instead of editing the file.
func SyncContract(root string, write bool) []string {
	return syncGeneratedSection(root, docPath, contractBegin, contractEnd, GenerateContract, write)
}

// SyncGenerated regenerates every generated section of the architecture and
// applier-compatibility documentation.
func SyncGenerated(root string, write bool) []string {
	problems := SyncContract(root, write)
	if len(problems) > 0 {
		return problems
	}
	return syncGeneratedSection(root, checksDocPath, checksBegin, checksEnd, GenerateChecks, write)
}
