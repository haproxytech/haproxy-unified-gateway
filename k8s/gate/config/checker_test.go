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

package config

import (
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/haproxy"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
	"github.com/stretchr/testify/require"
)

// TestValidateInstanceID tests the validation of Configuration.InstanceID
func TestValidateInstanceID(t *testing.T) {
	tests := []struct {
		// name of the test
		name string

		// instanceID to validate
		instanceID string

		// expectedErrMsg if the validation fails. Empty string if the validation succeeds.
		expectedErrMsg string
	}{
		{
			name:           "Empty string: Valid ID: case where there is one instance of hug in the process (ie when it not used as a lib)",
			instanceID:     "",
			expectedErrMsg: "",
		},
		{
			name:           "Valid ID - single character",
			instanceID:     "a",
			expectedErrMsg: "",
		},
		{
			name:           "Valid ID - single underscore",
			instanceID:     "_",
			expectedErrMsg: "",
		},
		{
			name:           "Valid ID - mixed characters",
			instanceID:     "abc123_Id",
			expectedErrMsg: "",
		},
		{
			name:           "Valid ID - long string",
			instanceID:     "valid_ID123_with_long_name",
			expectedErrMsg: "",
		},
		{
			name:           "Invalid ID - starts with a number",
			instanceID:     "1invalidID",
			expectedErrMsg: `invalid instance ID "1invalidID": must match ^[a-zA-Z_][a-zA-Z0-9_]*$`,
		},
		{
			name:           "Invalid ID - contains invalid characters",
			instanceID:     "Invalid-ID:!",
			expectedErrMsg: `invalid instance ID "Invalid-ID:!": must match ^[a-zA-Z_][a-zA-Z0-9_]*$`,
		},
		{
			name:           "Invalid ID - contains spaces",
			instanceID:     "invalid ID",
			expectedErrMsg: `invalid instance ID "invalid ID": must match ^[a-zA-Z_][a-zA-Z0-9_]*$`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateInstanceID(tt.instanceID)
			if tt.expectedErrMsg == "" {
				require.NoError(t, err, "Expected no error but got one")
			} else {
				require.EqualError(t, err, tt.expectedErrMsg)
			}
		})
	}
}

// TestConfiguration_Check tests the validation of Configuration
func TestConfiguration_Check(t *testing.T) {
	tests := []struct {
		// name of the test
		name string

		// config is a function that returns the Configuration to check.
		// Note: we don't use opts to create it because opts may do preflight check.
		config func() *Configuration

		// expectedErrMsg if the validation fails. Empty string if the validation succeeds.
		expectedErrMsg string
	}{
		{
			name:           "Valid minimal",
			config:         getMinimalConfiguration,
			expectedErrMsg: "",
		},
		{
			name: "Valid with instanceID",
			config: func() *Configuration {
				conf := getMinimalConfiguration()
				conf.InstanceID = "instance_123"
				return conf
			},
			expectedErrMsg: "",
		},
		{
			name: "Invalid - missing default section name",
			config: func() *Configuration {
				conf := getMinimalConfiguration()
				conf.HaproxyParams.DefaultsSectionName = ""
				return conf
			},
			expectedErrMsg: `defaults section name is not set`,
		},
		{
			name: "Invalid  instanceID",
			config: func() *Configuration {
				conf := getMinimalConfiguration()
				conf.InstanceID = "1_invalid_id"
				return conf
			},
			expectedErrMsg: `invalid instance ID "1_invalid_id": must match ^[a-zA-Z_][a-zA-Z0-9_]*$`,
		},
		{
			name: "Invalid - missing linkID",
			config: func() *Configuration {
				conf := getMinimalConfiguration()
				conf.HaproxyParams.LinkID = ""
				return conf
			},
			expectedErrMsg: `link ID is not set`,
		},
		{
			name: "Invalid - missing base logger",
			config: func() *Configuration {
				conf := getMinimalConfiguration()
				conf.Logger = nil
				return conf
			},
			expectedErrMsg: `logger is not set`,
		},
		{
			name: "Invalid - missing log handler",
			config: func() *Configuration {
				conf := getMinimalConfiguration()
				conf.LogHandler = nil
				return conf
			},
			expectedErrMsg: `log handler is not set`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config().Check()

			if tt.expectedErrMsg == "" {
				require.NoError(t, err, "Expected no error but got one")
			} else {
				require.EqualError(t, err, tt.expectedErrMsg)
			}

		})
	}
}

// getMinimalConfiguration returns a minimal valid Configuration
func getMinimalConfiguration() *Configuration {
	slogger, logHandler := NewBaseLogger(logging.LogHandlerTypeJSON, logging.DefaultLevel, logging.DefaultLogLevelPerCategory)

	cfg := &Configuration{
		InitialStructuredHaproxyConfOK: true, // todo remove this field and check conf instead
		HaproxyParams: haproxy.HaproxyConfParams{
			DefaultsSectionName: "defaults",
			LinkID:              "link-123",
		},
		Logger:     slogger,
		LogHandler: logHandler,
	}
	return cfg
}
