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
package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFailureMessageNamesTheJobAndThePipeline(t *testing.T) {
	msg := failureMessage("conformance-parallel-GW-API-1_7_0:1/1", "https://gitlab.example/pipelines/1")

	assert.Contains(t, msg, "conformance-parallel-GW-API-1_7_0:1/1")
	assert.Contains(t, msg, "https://gitlab.example/pipelines/1")
}

func TestFailureMessageIsNotConformanceSpecific(t *testing.T) {
	msg := failureMessage("tests-flat-storage-GW-API-1_7_0", "https://gitlab.example/pipelines/42")

	assert.NotContains(t, msg, "Conformance")
}
