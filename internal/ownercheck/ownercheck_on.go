// Copyright 2026 HAProxy Technologies LLC
// SPDX-License-Identifier: Apache-2.0

//go:build ownercheck

package ownercheck

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

const (
	GateTree = "gate-tree"
	Applier  = "applier"
)

var (
	mu     sync.Mutex
	owners = map[string]map[int64]struct{}{}
	touch  = map[string]map[int64]int{}
)

// ID returns the current goroutine id, parsed from runtime.Stack's first line.
func ID() int64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	line := strings.TrimPrefix(string(buf[:n]), "goroutine ")
	end := strings.IndexByte(line, ' ')
	id, _ := strconv.ParseInt(line[:end], 10, 64)
	return id
}

// Claim marks the calling goroutine as an owner of the domain. Only the
// GateTree domain is single-owner: a second batch goroutine claiming it while
// one is active panics. The applier domain accepts several claimers because
// sequential tests may leave a worker goroutine winding down when the next
// test starts; Check still rejects every goroutine that did not claim it.
func Claim(domain string) {
	id := ID()
	mu.Lock()
	defer mu.Unlock()
	set := owners[domain]
	if set == nil {
		set = map[int64]struct{}{}
		owners[domain] = set
	}
	if domain == GateTree {
		for owner := range set {
			if owner != id {
				panic(fmt.Sprintf("ownership: GateTree already claimed by goroutine %d, claimed by %d", owner, id))
			}
		}
	}
	set[id] = struct{}{}
}

func Release(domain string) {
	id := ID()
	mu.Lock()
	defer mu.Unlock()
	delete(owners[domain], id)
}

// Check records a touch of the domain and fails when another goroutine claimed
// the domain. With no claim active, direct calls from tests are allowed.
func Check(domain string) {
	id := ID()
	mu.Lock()
	defer mu.Unlock()
	t := touch[domain]
	if t == nil {
		t = map[int64]int{}
		touch[domain] = t
	}
	t[id]++
	set := owners[domain]
	if len(set) == 0 {
		return
	}
	if _, ok := set[id]; !ok {
		panic(fmt.Sprintf("ownership: %s touched by goroutine %d, owned by %v", domain, id, set))
	}
}

// Reset clears the recorded ownership and touch state. Tests call it to
// isolate themselves from earlier tests in the same binary.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	owners = map[string]map[int64]struct{}{}
	touch = map[string]map[int64]int{}
}

// Touches returns a copy of the per-goroutine Check counts for a domain.
func Touches(domain string) map[int64]int {
	mu.Lock()
	defer mu.Unlock()
	out := make(map[int64]int, len(touch[domain]))
	for id, n := range touch[domain] {
		out[id] = n
	}
	return out
}
