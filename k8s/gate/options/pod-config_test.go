// Copyright 2026 HAProxy Technologies LLC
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

package opt

import (
	"os"
	"testing"

	controller "github.com/haproxytech/haproxy-unified-gateway/k8s/gate"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/config"
	"github.com/stretchr/testify/require"
)

//revive:disable:line-length-limit

func TestControllerPodConfig(t *testing.T) {
	cfg := &config.Configuration{}
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: "10.0.0.1", Namespace: "default", Name: "hug-controller"})(cfg)
	require.NoError(t, err)
	require.Equal(t, "default", cfg.ControllerPodConfig.Namespace)
	require.Equal(t, "hug-controller", cfg.ControllerPodConfig.Name)
	require.Equal(t, "10.0.0.1", cfg.ControllerPodConfig.PodIP)
}

func TestControllerPodConfigApplyDefaultsOnConfDoesNotOverride(t *testing.T) {
	expectedNamespace := "ns-test-1"
	expectedName := "pod-1"
	expectedIP := "10.0.0.1"

	// check var exist and are not equal to expected values to be sure that applying default does not override them.
	envVarSanityCheck(t, expectedNamespace, expectedName, expectedIP)

	// create configuration with ControllerPodConfig
	cfg := &config.Configuration{}
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: expectedIP, Namespace: expectedNamespace, Name: expectedName})(cfg)
	require.NoError(t, err)
	require.Equal(t, expectedNamespace, cfg.ControllerPodConfig.Namespace)
	require.Equal(t, expectedName, cfg.ControllerPodConfig.Name)
	require.Equal(t, expectedIP, cfg.ControllerPodConfig.PodIP)

	// apply defaults
	require.NoError(t, cfg.ApplyDefaults())
	require.Equal(t, expectedNamespace, cfg.ControllerPodConfig.Namespace)
	require.Equal(t, expectedName, cfg.ControllerPodConfig.Name)
	require.Equal(t, expectedIP, cfg.ControllerPodConfig.PodIP)
}

func TestControllerPodConfigNewControllerDoesNotOverride(t *testing.T) {
	expectedNamespace := "ns-test-1"
	expectedName := "pod-1"
	expectedIP := "10.0.0.1"

	envVarSanityCheck(t, expectedNamespace, expectedName, expectedIP)

	ctrl, err := controller.New(config.GateConfigOptions{ControllerPodConfig(config.ControllerPodConfig{PodIP: expectedIP, Namespace: expectedNamespace, Name: expectedName})})
	require.NoError(t, err)

	require.Equal(t, expectedNamespace, ctrl.Configuration.ControllerPodConfig.Namespace)
	require.Equal(t, expectedName, ctrl.Configuration.ControllerPodConfig.Name)
	require.Equal(t, expectedIP, ctrl.Configuration.ControllerPodConfig.PodIP)
}

func TestControllerPodConfEmptyNamespace(t *testing.T) {
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: "1.2.3.4", Namespace: "", Name: "foo"})(&config.Configuration{})
	require.ErrorContains(t, err, `namespace cannot be empty`)
}

func TestControllerPodConfInvalidNamespace(t *testing.T) {
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: "1.2.3.4", Namespace: "not valid", Name: "foo"})(&config.Configuration{})
	require.ErrorContains(t, err, `namespace "not valid" is not a valid DNS subdomain: a lowercase RFC 1123 subdomain must consist of lower case alphanumeric characters, '-' or '.', and must start and end with an alphanumeric character (e.g. 'example.com', regex used for validation is '[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*')`)
}

func TestControllerPodConfEmptyName(t *testing.T) {
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: "1.2.3.4", Namespace: "ns-1", Name: ""})(&config.Configuration{})
	require.ErrorContains(t, err, `name cannot be empty`)
}

func TestControllerPodConfInvalidName(t *testing.T) {
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: "1.2.3.4", Namespace: "ns-1", Name: "not valid"})(&config.Configuration{})
	require.ErrorContains(t, err, `name "not valid" is not a valid DNS subdomain: a lowercase RFC 1123 subdomain must consist of lower case alphanumeric characters, '-' or '.', and must start and end with an alphanumeric character (e.g. 'example.com', regex used for validation is '[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*')`)
}

func TestControllerPodConfEmptyIP(t *testing.T) {
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: "", Namespace: "ns-1", Name: "foo-12"})(&config.Configuration{})
	require.ErrorContains(t, err, `podIP cannot be empty`)
}

func TestControllerPodConfInvalidIP(t *testing.T) {
	err := ControllerPodConfig(config.ControllerPodConfig{PodIP: "s1.2.3.4", Namespace: "ns-1", Name: "foo-12"})(&config.Configuration{})
	require.ErrorContains(t, err, `PodIP: Invalid value: "s1.2.3.4": must be a valid IP address, (e.g. 10.9.8.7 or 2001:db8::ffff`)
}

func envVarSanityCheck(t *testing.T, expectedNamespace string, expectedName string, expectedIP string) {
	t.Helper()

	os.Getenv("POD_NAMESPACE")
	require.NotEmpty(t, os.Getenv("POD_NAMESPACE"), "POD_NAMESPACE environment variable must be set")
	require.NotEqual(t, expectedNamespace, os.Getenv("POD_NAMESPACE"), "POD_NAMESPACE environment variable must not be %s for testing purpose", expectedNamespace)

	os.Getenv("POD_NAME")
	require.NotEmpty(t, os.Getenv("POD_NAME"), "POD_NAME environment variable must be set")
	require.NotEqual(t, expectedName, os.Getenv("POD_NAME"), "POD_NAME environment variable must not be %s for testing purpose", expectedName)

	os.Getenv("POD_IP")
	require.NotEmpty(t, os.Getenv("POD_IP"), "POD_IP environment variable must be set")
	require.NotEqual(t, expectedIP, os.Getenv("POD_IP"), "POD_IP environment variable must not be %s for testing purpose", expectedIP)
}
