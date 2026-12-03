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
package config

import (
	"fmt"
	"os"
	"time"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy/storage"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
)

const (
	// defaultControllerName is the default name of the controller.
	defaultControllerName         = "gate.haproxy.org/hug"
	defaultLeaderElectionLockName = "hug-leader-election-lock"
	defaultSyncPeriod             = 5 * time.Second
	defaultFrontendNameTemplate   = "{{ .LINK_ID }}_{{ .GATEWAY_NAMESPACE}}_{{ .GATEWAY_NAME }}_{{ .LISTENER_NAME }}"
	defaultBackendNameTemplate    = "{{ .LINK_ID }}_{{ .SERVICE_NAMESPACE}}_{{ .SERVICE_NAME }}_{{ .SERVICE_PORT}}_{{ .FILTER_HASH}}"
	defaultServerNameTemplate     = "SRV_{{ .POD_IP_PORT_HASH}}"
	DefaultWaitForRuntimeTimeout  = 10 * time.Second
	DefaultCertsDirName           = "certs"
	DefaultCertFilesDirName       = "certlists"
	DefaultMapsDirName            = "maps"
	DefaultErrFilesDirName        = "errorfiles"
	DefaultPatternDirName         = "patterns"
)

// ApplyDefaults to Configuration fields if they are not already set and returns an error if invalid.
// Some default values like Configuration.ControllerPodConfig get their value from environment variables, if these variable are not initalized an error is returned.
func (cfg *Configuration) ApplyDefaults() error {
	// Logging Defaults
	if cfg.LogHandler == nil {
		if cfg.LogHandlerType == "" {
			cfg.LogHandlerType = logging.LogHandlerTypeJSON
		}

		slogger, logHandler := NewBaseLogger(cfg.LogHandlerType, logging.DefaultLevel, logging.DefaultLogLevelPerCategory)
		cfg.Logger = slogger
		cfg.LogHandler = logHandler
	}

	cfg.LeaderElectionConfig.LockName = defaultLeaderElectionLockName
	if cfg.ControllerName == "" {
		cfg.ControllerName = defaultControllerName
	}
	if cfg.SyncPeriod == 0 {
		cfg.SyncPeriod = defaultSyncPeriod
	}
	// StartupSyncPeriod if not defined is equal to SyncPeriod
	if cfg.StartupSyncPeriod == 0 {
		cfg.StartupSyncPeriod = cfg.SyncPeriod
	}
	if cfg.HaproxyParams.FrontendNameTemplate == "" {
		cfg.HaproxyParams.FrontendNameTemplate = defaultFrontendNameTemplate
	}
	if cfg.HaproxyParams.BackendNameTemplate == "" {
		cfg.HaproxyParams.BackendNameTemplate = defaultBackendNameTemplate
	}
	if cfg.HaproxyParams.ServerNameTemplate == "" {
		cfg.HaproxyParams.ServerNameTemplate = defaultServerNameTemplate
	}
	if cfg.HaproxyParams.LinkID == "" {
		cfg.HaproxyParams.LinkID = "hug"
	}
	if cfg.HaproxyParams.TimeoutWaitForRuntime == 0 {
		cfg.HaproxyParams.TimeoutWaitForRuntime = DefaultWaitForRuntimeTimeout
	}
	if cfg.HaproxyParams.StoreCertificateStructureType == "" {
		cfg.HaproxyParams.StoreCertificateStructureType = storage.StructureTypeCertDefault
	}
	if cfg.HaproxyParams.StoreMapsStructureType == "" {
		cfg.HaproxyParams.StoreMapsStructureType = storage.StructureTypeMapsDefault
	}
	if cfg.HaproxyParams.HaproxyDirs.CertsDir == "" {
		cfg.HaproxyParams.HaproxyDirs.CertsDir = DefaultCertsDirName
	}
	if cfg.HaproxyParams.HaproxyDirs.CertListDir == "" {
		cfg.HaproxyParams.HaproxyDirs.CertListDir = DefaultCertFilesDirName
	}
	if cfg.HaproxyParams.HaproxyDirs.MapsDir == "" {
		cfg.HaproxyParams.HaproxyDirs.MapsDir = DefaultMapsDirName
	}
	if cfg.HaproxyParams.HaproxyDirs.ErrFileDir == "" {
		cfg.HaproxyParams.HaproxyDirs.ErrFileDir = DefaultErrFilesDirName
	}
	if cfg.HaproxyParams.HaproxyDirs.PatternDir == "" {
		cfg.HaproxyParams.HaproxyDirs.PatternDir = DefaultPatternDirName
	}

	if cfg.ControllerPodConfig.Namespace == "" || cfg.ControllerPodConfig.Name == "" || cfg.ControllerPodConfig.PodIP == "" {
		ctrlPodConfig, err := getControllerPodConfig()
		if err != nil {
			return err
		}
		cfg.ControllerPodConfig = ctrlPodConfig
	}
	return nil
}

// getControllerPodConfig retrieves the Pod's configuration including IP, Namespace, and Name from environment variables.
func getControllerPodConfig() (ControllerPodConfig, error) {
	podIP, err := getValueFromEnv("POD_IP")
	if err != nil {
		return ControllerPodConfig{}, err
	}

	ns, err := getValueFromEnv("POD_NAMESPACE")
	if err != nil {
		return ControllerPodConfig{}, err
	}

	name, err := getValueFromEnv("POD_NAME")
	if err != nil {
		return ControllerPodConfig{}, err
	}

	c := ControllerPodConfig{
		PodIP:     podIP,
		Namespace: ns,
		Name:      name,
	}

	return c, nil
}

// getValueFromEnv retrieves the value of an environment variable and returns an error if the variable is not set.
func getValueFromEnv(key string) (string, error) {
	val := os.Getenv(key)
	if val == "" {
		return "", fmt.Errorf("environment variable %s not set", key)
	}

	return val, nil
}
