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
package haproxy

import (
	"fmt"
	"strings"
	"time"

	"github.com/haproxytech/client-native/v6/models"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/utils"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// applyHTTPRouteSessionPersistence applies cookie-based session persistence.
// A nil or non-cookie setting leaves the backend alone.
// An invalid absolute timeout returns an error and still applies the cookie.
func applyHTTPRouteSessionPersistence(backend *models.Backend, persistence *gatewayv1.SessionPersistence) error {
	if persistence == nil || utils.PointerDefaultValueIfNil(persistence.Type) != gatewayv1.CookieBasedSessionPersistence {
		return nil
	}

	var sessionName string
	if persistence.Cookie != nil {
		sessionName = string(utils.PointerDefaultValueIfNil(persistence.Cookie.Name))
	}
	if sessionName == "" {
		sessionName = fmt.Sprintf("gwapi-%s", strings.ToLower(backend.Name))
	}

	cookie := &models.Cookie{
		Name:     &sessionName,
		Type:     "insert",
		Nocache:  true,
		Indirect: true,
		Dynamic:  true,
		Domains:  []*models.Domain{},
	}

	var err error
	if persistence.AbsoluteTimeout != nil {
		var absoluteTimeout time.Duration
		absoluteTimeout, err = time.ParseDuration(string(*persistence.AbsoluteTimeout))
		if err == nil {
			cookie.Maxlife = int64(absoluteTimeout.Seconds())
		}
	}

	backend.Cookie = cookie
	backend.BackendBase.DynamicCookieKey = cookieKey
	return err
}

// applyHTTPRouteTimeouts applies the backend request timeout as the server timeout.
// A nil setting leaves the backend alone. An invalid duration changes nothing.
func applyHTTPRouteTimeouts(backend *models.Backend, timeouts *gatewayv1.HTTPRouteTimeouts) {
	if timeouts == nil {
		return
	}

	// At this time, HAProxy does not provide a way to configure the timeout for the request
	// So we will only configure the timeout for the backend request
	if timeouts.BackendRequest == nil {
		return
	}

	requestTimeout, err := time.ParseDuration(string(*timeouts.BackendRequest))
	if err != nil {
		return
	}
	v := int64(requestTimeout.Seconds() * 1000)
	backend.ServerTimeout = &v
}

// applyHTTPRouteRetry writes a validated route retry onto its backend.
// A nil retry leaves the backend alone.
func applyHTTPRouteRetry(backend *models.Backend, retry *gatewayv1.HTTPRouteRetry) {
	if retry == nil {
		return
	}

	// The Gateway API default is 1
	if retry.Attempts != nil {
		backend.Retries = new(int64(*retry.Attempts))
	} else {
		backend.Retries = new(int64(1))
	}

	// retry-on replaces inherited conditions, so connection failures are restated.
	var retryOn strings.Builder
	retryOn.WriteString("conn-failure 0rtt-rejected")
	for _, code := range retry.Codes {
		retryOn.WriteString(" ")
		fmt.Fprintf(&retryOn, "%d", code)
	}
	backend.RetryOn = retryOn.String()
}
