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
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// RegexValidator reports whether pattern compiles in the regex dialect of the
// HAProxy that will load the map. A nil validator skips the engine-specific
// check: the Go RE2 checks in ValidateRegexPath still apply.
type RegexValidator func(pattern string) error

var haproxyRegexError = regexp.MustCompile(`regex '.*' is invalid(?: \(error=(.*), erroffset=\d+\))?`)

const regexProbeConfig = `defaults
  mode http
  timeout connect 1s
  timeout client 1s
  timeout server 1s
frontend probe
  bind 127.0.0.1:1
  http-request set-var(txn.probe) path,map_reg(%s)
`

// NewHAProxyRegexValidator returns a RegexValidator that asks binary itself
// whether it can compile the pattern. Go and HAProxy read regular expressions
// differently, and a map file holding one HAProxy refuses keeps it from
// starting. Verdicts are cached in the returned closure, so every instance owns
// its cache. An empty binary, or a probe that cannot run, accepts.
func NewHAProxyRegexValidator(binary string) RegexValidator {
	var verdicts sync.Map
	return func(pattern string) error {
		if binary == "" {
			return nil
		}
		if verdict, ok := verdicts.Load(pattern); ok {
			return verdictError(verdict.(string))
		}

		dir, err := os.MkdirTemp("", "hug-regex-probe")
		if err != nil {
			return nil
		}
		defer os.RemoveAll(dir)
		mapFile := filepath.Join(dir, "probe.map")
		cfgFile := filepath.Join(dir, "probe.cfg")
		if os.WriteFile(mapFile, []byte(pattern+" probe\n"), 0o600) != nil ||
			os.WriteFile(cfgFile, fmt.Appendf(nil, regexProbeConfig, mapFile), 0o600) != nil {
			return nil
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, binary, "-c", "-f", cfgFile).CombinedOutput()
		verdict := ""
		if err != nil {
			found := haproxyRegexError.FindSubmatch(out)
			if found == nil {
				// Not a verdict on the pattern: do not cache, do not reject.
				return nil
			}
			verdict = "HAProxy cannot compile it"
			if len(found[1]) > 0 {
				verdict += ": " + string(found[1])
			}
		}
		verdicts.Store(pattern, verdict)
		return verdictError(verdict)
	}
}

func verdictError(verdict string) error {
	if verdict == "" {
		return nil
	}
	return errors.New(verdict)
}
