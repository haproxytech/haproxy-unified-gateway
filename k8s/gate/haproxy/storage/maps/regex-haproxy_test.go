// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package maps

import (
	"os/exec"
	"strings"
	"testing"
)

func useHAProxyBinary(t *testing.T, binary string) {
	t.Helper()
	previous := HAProxyBinary
	HAProxyBinary = binary
	regexVerdicts.Clear()
	t.Cleanup(func() {
		HAProxyBinary = previous
		regexVerdicts.Clear()
	})
}

// Go accepts these patterns and HAProxy cannot compile them: loaded from a
// map file, any of them stops HAProxy from starting.
func TestRegexPathHAProxyCannotCompileIsRejected(t *testing.T) {
	binary, err := exec.LookPath("haproxy")
	if err != nil {
		t.Skip("haproxy not available")
	}
	useHAProxyBinary(t, binary)

	for _, value := range []string{`/\x{100}`, `/[[.a.]]`, `^/[[=a=]]`} {
		err := ValidateRegexPath(value)
		if err == nil || !strings.Contains(err.Error(), "HAProxy cannot compile it") {
			t.Errorf("ValidateRegexPath(%q) = %v; want an HAProxy compile error", value, err)
		}
	}
	for _, value := range []string{`/v[0-9]+/users`, `^/(a|b)/c`} {
		if err := ValidateRegexPath(value); err != nil {
			t.Errorf("ValidateRegexPath(%q) = %v; want accepted", value, err)
		}
	}
}

// A check that cannot run must not reject every regular expression route.
func TestRegexPathIsAcceptedWhenHAProxyCannotRun(t *testing.T) {
	for _, binary := range []string{"", "/nonexistent/haproxy", "echo"} {
		useHAProxyBinary(t, binary)
		if err := ValidateRegexPath(`/\x{100}`); err != nil {
			t.Errorf("binary %q: ValidateRegexPath = %v; want accepted", binary, err)
		}
	}
}
