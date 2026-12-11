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
	"errors"
	"testing"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/config"
)

func TestRegexValidatorOption(t *testing.T) {
	var conf config.Configuration
	want := errors.New("engine refused it")

	if err := RegexValidator(func(string) error { return want })(&conf); err != nil {
		t.Fatalf("RegexValidator() = %v, want nil", err)
	}
	if conf.RegexValidator == nil {
		t.Fatal("RegexValidator() did not set the configuration field")
	}
	if err := conf.RegexValidator("/x"); !errors.Is(err, want) {
		t.Errorf("configured validator = %v, want %v", err, want)
	}
}

func TestRegexValidatorOptionNilClears(t *testing.T) {
	var conf config.Configuration
	conf.RegexValidator = func(string) error { return errors.New("previous") }

	if err := RegexValidator(nil)(&conf); err != nil {
		t.Fatalf("RegexValidator(nil) = %v, want nil", err)
	}
	if conf.RegexValidator != nil {
		t.Error("RegexValidator(nil) did not clear the configuration field")
	}
}
