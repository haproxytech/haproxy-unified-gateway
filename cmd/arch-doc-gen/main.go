// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/haproxytech/haproxy-unified-gateway/internal/archdoc"
)

func main() {
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "fail when the generated section is out of date instead of writing it")
	flag.Parse()
	problems := archdoc.SyncGenerated(*root, !*check)
	for _, p := range problems {
		_, _ = fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}
