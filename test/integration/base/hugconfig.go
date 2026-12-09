//
// Copyright 2025 HAProxy Technologies LLC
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

package base

import (
	"log/slog"
	"os"
	"path"
	"testing"
	"time"

	v3 "github.com/haproxytech/haproxy-unified-gateway/api/gate/v3"
	hugconfig "github.com/haproxytech/haproxy-unified-gateway/hug/configuration"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
)

const TestControllerName = "gate.haproxy.org/hug"

func hugConfig(test *IntTest, t *testing.T) hugconfig.HUGConfig {
	cfgDir := os.Getenv("HAPROXY_CFG_DIR")
	if cfgDir == "" {
		tmpDir := os.TempDir()
		cfgDir = path.Join(tmpDir, "hug", test.Namespace)
		t.Logf("Haproxy config path: %s", cfgDir)
	}

	haproxyBinDir := os.Getenv("HAPROXY_BIN")
	external := hugconfig.External{
		External:      true,
		CfgDir:        cfgDir,
		HaproxyBinary: haproxyBinDir,
		RuntimeDir:    cfgDir,
		StateDir:      cfgDir,
	}

	hconfig := hugconfig.HUGConfig{
		SyncPeriod:        time.Second,
		StartupSyncPeriod: 2 * time.Second,
		ControllerConfCRD: hugconfig.NamespaceNameValue{Name: hugConfNsName.Name, Namespace: hugConfNsName.Namespace},
		ControllerName:    TestControllerName,
		Namespaces:        append([]string{test.Namespace, "other", hugConfNsName.Namespace}, test.ExtraNamespaces...),
		LogType:           string(logging.LogHandlerTypeText),
		DefaultLogLevel:   slog.LevelDebug,
		LogSettings: map[v3.Category]slog.Level{
			logging.LogCategoryK8s:           slog.LevelInfo,
			logging.LogCategoryGate:          slog.LevelDebug,
			logging.LogCategoryStatus:        slog.LevelDebug,
			logging.LogCategoryBatch:         slog.LevelInfo,
			logging.LogCategoryApp:           slog.LevelDebug,
			logging.LogCategoryCertsStorage:  slog.LevelDebug,
			logging.LogCategoryHaproxyCfgMgr: slog.LevelDebug,
			logging.LogCategoryHugService:    slog.LevelDebug,
			logging.LogCategoryMapsStorage:   slog.LevelDebug,
		},
		EnableIngress: test.EnableIngress,
		GWAPICompat:   test.GWAPICompat,
		// Identify the HUG Kubernetes service so controller addresses can be
		// resolved (used for Gateway and Ingress LoadBalancer status). Init does
		// not apply this default, so set it explicitly here.
		HugServiceLabel: hugconfig.LabelSelectorValue{Key: "app.kubernetes.io/name", Value: "haproxy-unified-gateway"},
		// The synthetic ingress gateway's frontend ports come from config, not
		// from a (port-substituted) manifest, so they would otherwise stay at the
		// fixed 8080/8443 defaults. Remap them through the test PortMap like every
		// other port, so per-package runs stay isolated and the map/crt-list paths
		// the assertions look up (which substitute 8080/8443) resolve to the
		// directories HUG actually writes (hug_http_<remapped>/…).
		HTTPIngressFrontendPort:  test.PortMap[8080],
		HTTPSIngressFrontendPort: test.PortMap[8443],
	}

	_ = hconfig.Init(external)
	return hconfig
}
