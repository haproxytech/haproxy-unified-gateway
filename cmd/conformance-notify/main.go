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

// Command conformance-notify posts a one-line failure notice to the Slack
// webhook the nightly conformance report already uses. The shared-mode run is
// non-blocking, so this message is how a failure becomes visible.
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/haproxytech/haproxy-unified-gateway/cmd/internal/slack"
)

// failureMessage names the job that failed and where to look.
func failureMessage(job, pipelineURL string) string {
	return fmt.Sprintf(":red_circle: Conformance run failed: %s - %s", job, pipelineURL)
}

func main() {
	text := failureMessage(os.Getenv("CI_JOB_NAME"), os.Getenv("CI_PIPELINE_URL"))
	if err := slack.Post(text); err != nil {
		log.Fatalf("Error posting to Slack: %v", err)
	}
}
