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

// HAProxyBinary is the HAProxy that loads the maps, set once at startup.
// Empty disables the compile check.
var HAProxyBinary string

// regexVerdicts caches the compile check per pattern: "" when HAProxy accepts it.
var regexVerdicts sync.Map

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

// compilesInHAProxy asks HAProxy itself whether it can compile pattern. Go and
// HAProxy read regular expressions differently, and a map file holding one
// HAProxy refuses keeps it from starting. A check that cannot run accepts.
func compilesInHAProxy(pattern string) error {
	if HAProxyBinary == "" {
		return nil
	}
	if verdict, ok := regexVerdicts.Load(pattern); ok {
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
	out, err := exec.CommandContext(ctx, HAProxyBinary, "-c", "-f", cfgFile).CombinedOutput()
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
	regexVerdicts.Store(pattern, verdict)
	return verdictError(verdict)
}

func verdictError(verdict string) error {
	if verdict == "" {
		return nil
	}
	return errors.New(verdict)
}
