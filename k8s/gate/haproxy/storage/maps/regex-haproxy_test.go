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
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The Gate library must run whichever compile check its embedder supplies: a
// standalone HUG wires the HAProxy probe, an embedder with no binary wires its
// own (or none).
func TestValidateRegexPathUsesInjectedValidator(t *testing.T) {
	var seen []string
	validator := func(pattern string) error {
		seen = append(seen, pattern)
		if pattern == "/refused" {
			return errors.New("refused by validator")
		}
		return nil
	}

	err := ValidateRegexPath("^/refused", validator)
	if err == nil || !strings.Contains(err.Error(), "refused by validator") {
		t.Fatalf("ValidateRegexPath with a refusing validator = %v, want the validator error", err)
	}
	if err := ValidateRegexPath("/accepted", validator); err != nil {
		t.Fatalf("ValidateRegexPath with an accepting validator = %v, want nil", err)
	}

	// A leading "^" is accepted by the Go checks; the validator sees the
	// pattern the map key wraps, without it.
	want := []string{"/refused", "/accepted"}
	if !slices.Equal(seen, want) {
		t.Errorf("validator saw %q, want %q", seen, want)
	}
}

// A nil validator means the embedder supplied no engine: the Go RE2 checks
// still reject a pattern outside the supported dialect and accept one that is
// only a PCRE2 problem.
func TestValidateRegexPathWithoutValidatorStillChecksGoDialect(t *testing.T) {
	if err := ValidateRegexPath("/one(?=two)", nil); err == nil {
		t.Error("nil validator accepted a pattern outside the Go dialect")
	}
	if err := ValidateRegexPath(`/\x{100}`, nil); err != nil {
		t.Errorf("nil validator rejected a Go-valid pattern: %v", err)
	}
}

// Go accepts these patterns and HAProxy cannot compile them: loaded from a
// map file, any of them stops HAProxy from starting.
func TestRegexPathHAProxyCannotCompileIsRejected(t *testing.T) {
	binary, err := exec.LookPath("haproxy")
	if err != nil {
		t.Skip("haproxy not available")
	}
	validator := NewHAProxyRegexValidator(binary)

	for _, value := range []string{`/\x{100}`, `/[[.a.]]`, `^/[[=a=]]`} {
		err := ValidateRegexPath(value, validator)
		if err == nil || !strings.Contains(err.Error(), "HAProxy cannot compile it") {
			t.Errorf("ValidateRegexPath(%q) = %v; want an HAProxy compile error", value, err)
		}
	}
	for _, value := range []string{`/v[0-9]+/users`, `^/(a|b)/c`} {
		if err := ValidateRegexPath(value, validator); err != nil {
			t.Errorf("ValidateRegexPath(%q) = %v; want accepted", value, err)
		}
	}
}

// A check that cannot run must not reject every regular expression route.
func TestRegexPathIsAcceptedWhenHAProxyCannotRun(t *testing.T) {
	for _, binary := range []string{"", "/nonexistent/haproxy", "echo"} {
		validator := NewHAProxyRegexValidator(binary)
		if err := ValidateRegexPath(`/\x{100}`, validator); err != nil {
			t.Errorf("binary %q: ValidateRegexPath = %v; want accepted", binary, err)
		}
	}
}
