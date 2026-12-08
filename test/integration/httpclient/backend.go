// Copyright 2026 HAProxy Technologies LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package httpclient

import (
	"context"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Env is what a backend needs from the running suite.
type Env struct {
	Ctx       context.Context
	Client    ctrlruntimeclient.Client
	Namespace string
}

// Backend is a test backend and the Kubernetes wiring that makes HUG send
// traffic to it.
type Backend interface {
	ServiceName() string
	Start(ctx context.Context) error
	Cleanup(ctx context.Context) error
}
