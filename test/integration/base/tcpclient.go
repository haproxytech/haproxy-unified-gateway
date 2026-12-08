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

package base

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"time"
)

// ExpectTCP connects to the suite's HAProxy on the template port's remapped
// value, writes payload, and expects the same bytes back from a TCP echo
// backend. It retries until the route is programmed and the backend answers.
func (b *BaseSuite) ExpectTCP(templatePort int, payload []byte) {
	b.recordRequest()
	target := fmt.Sprintf("127.0.0.1:%d", b.IntTest().PortMap[templatePort])

	var got []byte
	matched := b.Eventually(func() bool {
		conn, err := net.DialTimeout("tcp", target, 2*time.Second)
		if err != nil {
			return false
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return false
		}
		if _, err := conn.Write(payload); err != nil {
			return false
		}
		got = make([]byte, len(payload))
		if _, err := io.ReadFull(conn, got); err != nil {
			return false
		}
		return bytes.Equal(got, payload)
	}, timeout, interval)
	if !matched {
		b.T().Fatalf("unexpected TCP echo on port %d: got %q, want %q", templatePort, got, payload)
	}
}
