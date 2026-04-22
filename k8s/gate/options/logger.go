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
	"log/slog"

	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/config"
	"github.com/haproxytech/haproxy-unified-gateway/k8s/gate/logging"
)

// Logger sets a custom slog.Handler in the configuration, wrapping it in a CategoryFilterHandler
// to enable per-category log level filtering. Returns an error if the handler is nil.
func Logger(handler slog.Handler) func(o *config.Configuration) error {
	return func(o *config.Configuration) error {
		if handler == nil {
			return errors.New("logger cannot be nil")
		}
		logger, logHandler := config.WrapAsCategoryFilterHandler(handler, logging.DefaultLevel, logging.DefaultLogLevelPerCategory)
		o.Logger = logger
		o.LogHandler = logHandler
		return nil
	}
}
