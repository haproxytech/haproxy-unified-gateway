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

// Package slack posts conformance messages to the team's Slack webhook.
package slack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
)

// WebhookEnv names the environment variable holding the webhook URL.
const WebhookEnv = "SLACK_CONFORMANCE_WEBHOOK"

// Post sends message to the conformance webhook. An unset webhook is not an
// error: the message is printed instead, so a run without the secret still
// leaves the text in its job log.
func Post(message string) error {
	webhookURL := os.Getenv(WebhookEnv)
	if webhookURL == "" {
		fmt.Println("SLACK_CONFORMANCE_WEBHOOK not set, skipping Slack notification")
		fmt.Println(message)
		return nil
	}

	payload, err := json.Marshal(map[string]string{"text": message})
	if err != nil {
		return err
	}
	resp, err := http.Post(webhookURL, "application/json", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	fmt.Printf("Slack response: %d\n", resp.StatusCode)
	return nil
}
