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
	"errors"
	"fmt"
	"regexp"
)

// Check the configuration and return an error if invalid.
// This can be different for EE or CE
func (c *Configuration) Check() error {
	if !c.InitialStructuredHaproxyConfOK {
		return errors.New("initial structured configuration is not set")
	}
	if c.HaproxyParams.DefaultsSectionName == "" {
		return errors.New("defaults section name is not set")
	}
	if c.HaproxyParams.LinkID == "" {
		return errors.New("link ID is not set")
	}
	if err := ValidateInstanceID(c.InstanceID); err != nil {
		return err
	}
	if c.Logger == nil {
		return errors.New("logger is not set")
	}

	if c.LogHandler == nil {
		return errors.New("log handler is not set")
	}

	if err := c.ControllerPodConfig.Validate(); err != nil {
		return fmt.Errorf("invalid controller pod config: %w", err)
	}
	return nil
}

const instanceIDPattern = `^[a-zA-Z_][a-zA-Z0-9_]*$`

var instanceIDRegex = regexp.MustCompile(instanceIDPattern)

// ValidateInstanceID check that if instanceID is set, it matches the regex ^[a-zA-Z_][a-zA-Z0-9_]*$
func ValidateInstanceID(instanceID string) error {
	if instanceID == "" {
		return nil
	}

	if !instanceIDRegex.MatchString(instanceID) {
		return fmt.Errorf("invalid instance ID %q: must match %s", instanceID, instanceIDPattern)
	}
	return nil
}
