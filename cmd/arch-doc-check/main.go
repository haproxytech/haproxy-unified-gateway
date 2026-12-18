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
	flag.Parse()
	problems := archdoc.Check(*root)
	for _, p := range problems {
		_, _ = fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}
