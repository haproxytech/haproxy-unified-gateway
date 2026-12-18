// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

//go:build !ownercheck

package ownercheck

// Domains of the apply architecture whose goroutine owner is checked.
const (
	GateTree = "gate-tree"
	Applier  = "applier"
)

func ID() int64 { return 0 }

func Claim(string) {}

func Release(string) {}

func Check(string) {}

func Touches(string) map[int64]int { return nil }

func Reset() {}
