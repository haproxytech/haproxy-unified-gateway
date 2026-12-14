// Copyright 2025 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package start

import (
	hugconfig "github.com/haproxytech/haproxy-unified-gateway/hug/configuration"
	"github.com/haproxytech/haproxy-unified-gateway/hug/startup"
	gateconfig "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/config"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/constants"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/diffs"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage/maps"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	opt "github.com/haproxytech/haproxy-unified-gateway/k8s/gate/options"

	"k8s.io/apimachinery/pkg/types"
)

// SetupGateConfig builds the gate options from the HUG flags. It also returns the
// ports the HAProxy stats frontend is bound to: they depend on the binds startup
// has just added to the configuration file, so they cannot be read before this
// runs, and listener validation needs them.
func SetupGateConfig(hugConfig hugconfig.HUGConfig) (gateconfig.GateConfigOptions, []uint16) {
	metricsConfig := gateconfig.MetricsConfig{
		Port:              hugConfig.ControllerPort,
		Enabled:           true,
		Secure:            false,
		AuthMode:          gateconfig.MetricsAuthMode(hugConfig.MetricsAuth),
		BasicAuthUser:     hugConfig.MetricsBasicAuthUser,
		BasicAuthPassword: hugConfig.MetricsBasicAuthPassword,
	}

	// kubeconfig := testKubeConfig
	kubeconfig := ""

	haproxyConfCh := make(chan diffs.HaproxyConfDiffs, 100)

	// Read the haproy.cfg file at startup, and initializes the library with the initial haproxy configuration
	linkID := "hug"
	initialStructured, err := startup.StructuredFromFile(hugConfig, linkID)
	if err != nil {
		panic(err)
	}

	// The ports this instance serves for its own management endpoints are never
	// available to a listener: the socket is held by this process or by the
	// HAProxy it drives, and refusing them here keeps a listener that could never
	// bind from being accepted (and from blocking every later reload). The stats
	// frontend is read from the file StructuredFromFile has just updated, so the
	// ports it really binds are known, not only the ones --stats-port names.
	statsFrontendPorts, err := startup.StatsFrontendPorts(hugConfig)
	if err != nil {
		panic(err)
	}
	portUnavailabilityReasons := hugConfig.PortUnavailabilityReasons(statsFrontendPorts)
	opts := gateconfig.GateConfigOptions{
		opt.KubeConfig(kubeconfig),
		opt.ControllerConfCRD(types.NamespacedName{
			Namespace: hugConfig.ControllerConfCRD.Namespace,
			Name:      hugConfig.ControllerConfCRD.Name,
		}),
		opt.SyncPeriod(hugConfig.SyncPeriod),
		opt.StartupSyncPeriod(hugConfig.StartupSyncPeriod),
		opt.MetricsConfig(metricsConfig),
		opt.LeaderElectionConfig(hugConfig.LeaderElectionEnabled),
		opt.ControllerName(hugConfig.ControllerName),
		opt.Namespaces(hugConfig.Namespaces),
		opt.Logging(logging.LogHandlerType(hugConfig.LogType), hugConfig.DefaultLogLevel, hugConfig.LogSettings),
		opt.HaproxyConfChannel(haproxyConfCh),
		opt.IPV4BindAddr(hugConfig.IPV4BindAddr),
		opt.IPV6BindAddr(hugConfig.IPV6BindAddr),
		opt.PortUnavailabilityReasons(portUnavailabilityReasons),
		opt.HaproxyDirs(hugConfig.HaproxyDirs),
		// Ask the HAProxy that loads the maps, not Go, whether a map_reg
		// pattern compiles.
		opt.RegexValidator(maps.NewHAProxyRegexValidator(hugConfig.HaproxyDirs.HaproxyBinary)),
		opt.LinkID(linkID),
		opt.InitialStructured(initialStructured),
		opt.CacheReSyncPeriod(hugConfig.CacheResyncPeriod),
		opt.DefaultsSectionName(constants.DefaultsSectionName),
		opt.RuntimeUpdate(gateconfig.DefaultWaitForRuntimeTimeout), // Send commands through runtime in Gate library
		opt.StoreCertificateOnDisk(true),                           // Store the certificates on disk
		opt.CertStorageType(storage.StructureTypeCertDefault),      // use the sub folder layout to stores certs
		opt.StoreMapsOnDisk(true),                                  // Store the maps on disk
		opt.MapStorageType(storage.StructureTypeMapsDefault),       // use the sub folder layout to stores maps
		opt.GatewayNsName(types.NamespacedName{
			Namespace: hugConfig.GatewayNsName.Namespace,
			Name:      hugConfig.GatewayNsName.Name,
		}), // If specified, only this Gateway will be watched, otherwise all Gateways will be watched.
		opt.HugServiceLabel(hugConfig.HugServiceLabel.Key, hugConfig.HugServiceLabel.Value),
		opt.HTTPIngressFrontendPort(hugConfig.HTTPIngressFrontendPort),
		opt.HTTPSIngressFrontendPort(hugConfig.HTTPSIngressFrontendPort),
		opt.IngressClass(hugConfig.IngressClass),
		opt.EmptyIngressClass(hugConfig.EmptyIngressClass),
		opt.EnableIngress(hugConfig.EnableIngress),
		opt.DisableIngressStatusUpdate(hugConfig.DisableIngressStatusUpdate),
		opt.GWAPICompat(hugConfig.GWAPICompat),
	}
	if hugConfig.DisableIPv4 {
		opts = append(opts, opt.DisableIPv4())
	}
	if hugConfig.DisableIPv6 {
		opts = append(opts, opt.DisableIPv6())
	}
	if hugConfig.AcceptProxy {
		opts = append(opts, opt.AcceptProxy())
	}
	return opts, statsFrontendPorts
}
