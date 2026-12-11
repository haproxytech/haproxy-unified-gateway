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
package api

import (
	"path/filepath"
	"testing"

	cfgoptions "github.com/haproxytech/client-native/v6/configuration/options"
	"github.com/stretchr/testify/require"
)

func resolveConfigurationOptions(t *testing.T, opts []cfgoptions.ConfigurationOption) cfgoptions.ConfigurationOptions {
	t.Helper()
	params := cfgoptions.ConfigurationOptions{}
	for _, opt := range opts {
		require.NoError(t, opt.Set(&params))
	}
	return params
}

// The aux directory is loaded after the main configuration at runtime, so the
// validation must see it too: a broken file there would otherwise pass the
// check and fail the reload, and a section defined there could not be
// referenced from a managed backend.
func TestConfigurationOptionsValidateTheAuxDirectoryWhenItExists(t *testing.T) {
	auxDir := t.TempDir()

	params := resolveConfigurationOptions(t, configurationOptions(
		t.TempDir(), "/etc/haproxy/haproxy.cfg", "/usr/local/sbin/haproxy", auxDir))

	require.Equal(t, []string{auxDir}, params.ValidateConfigFilesAfter,
		"the aux directory is validated after the main configuration, as it is loaded")
	require.Empty(t, params.ValidateConfigFilesBefore)
}

// Passing a missing directory to haproxy -c would make every validation fail.
func TestConfigurationOptionsSkipAMissingAuxDirectory(t *testing.T) {
	auxDir := filepath.Join(t.TempDir(), "missing")

	params := resolveConfigurationOptions(t, configurationOptions(
		t.TempDir(), "/etc/haproxy/haproxy.cfg", "/usr/local/sbin/haproxy", auxDir))

	require.Empty(t, params.ValidateConfigFilesAfter)
}
