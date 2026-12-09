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
package haproxy

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An error on a later line of a batch used to be invisible: only the first four
// bytes were checked, so a successful first command hid a failed second one.
func TestRawRuntimeErrorFindsAnyLine(t *testing.T) {
	t.Run("an error after a silent successful command", func(t *testing.T) {
		err := rawRuntimeError("\n[3]: Server 'be/SRV_1' not found.\n")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("no error in a silent reply", func(t *testing.T) {
		assert.NoError(t, rawRuntimeError("\n\n"))
	})

	t.Run("every severity prefix is an error", func(t *testing.T) {
		for _, prefix := range []string{"[0]:", "[1]:", "[2]:", "[3]:"} {
			assert.Error(t, rawRuntimeError(prefix+" something went wrong"), prefix)
		}
	})
}

func TestSplitRuntimeInfo(t *testing.T) {
	const info = "Name: HAProxy\nVersion: 3.0.0\nRelease_date: 2024/05/01\n"

	t.Run("a command body followed by the completion trailer", func(t *testing.T) {
		body, gotInfo, err := splitRuntimeInfo("1\n# be_id be_name\nrow\n\n" + info)
		require.NoError(t, err)
		assert.Equal(t, "1\n# be_id be_name\nrow", body)
		assert.Equal(t, info, gotInfo)
	})

	t.Run("a silent command starts with the trailer", func(t *testing.T) {
		body, _, err := splitRuntimeInfo(info)
		require.NoError(t, err)
		assert.Empty(t, body)
	})

	t.Run("a missing trailer cannot be read as success", func(t *testing.T) {
		_, _, err := splitRuntimeInfo("[3]: partial reply")
		assert.Error(t, err)
	})

	t.Run("a truncated trailer cannot be read as success", func(t *testing.T) {
		_, _, err := splitRuntimeInfo("body\n\nName: HAProxy\nVersion: ")
		assert.Error(t, err)
	})
}

func TestRuntimeTarget(t *testing.T) {
	_, err := runtimeServerTarget("be", "SRV_1")
	require.NoError(t, err)
	for _, name := range []string{"", "be srv", "be;srv", "be/srv"} {
		_, err := runtimeServerTarget(name, "SRV_1")
		assert.Error(t, err, name)
	}
}

func TestRuntimeTargetAbsent(t *testing.T) {
	for _, message := range []string{"Can't find backend.", "No such backend.", "No such server."} {
		assert.True(t, runtimeTargetAbsent(&runtimeCommandError{message: message}), message)
	}
	assert.False(t, runtimeTargetAbsent(&runtimeCommandError{message: "Only servers in maintenance mode can be removed."}))
	assert.False(t, runtimeTargetAbsent(assert.AnError))
}

const stateHeader = "# be_id be_name srv_id srv_name srv_addr srv_op_state srv_admin_state " +
	"srv_uweight srv_iweight srv_time_since_last_change srv_check_status srv_check_result " +
	"srv_check_health srv_check_state srv_agent_state bk_f_forced_id srv_f_forced_id srv_fqdn " +
	"srv_port srvrecord srv_use_ssl srv_check_port srv_check_addr srv_agent_addr srv_agent_port"

func stateRow(name, admin string) string {
	return "1 be 2 " + name + " 10.0.0.1 2 " + admin + " 1 1 0 0 0 0 0 0 0 0 - 8080 - 0 0 - - -"
}

func TestParseRuntimeServerState(t *testing.T) {
	table := "1\n" + stateHeader + "\n" + stateRow("SRV_1", "0") + "\n" + stateRow("SRV_2", "2") + "\n"

	t.Run("reports every requested server and its administrative state", func(t *testing.T) {
		states, err := parseRuntimeServerState(table, "be", []string{"SRV_1", "SRV_2", "SRV_3"})
		require.NoError(t, err)
		assert.Equal(t, runtimeServerState{AdminState: "ready"}, states["SRV_1"])
		assert.Equal(t, runtimeServerState{AdminState: "maint"}, states["SRV_2"])
		_, present := states["SRV_3"]
		assert.False(t, present, "a server absent from a valid table is absent")
	})

	t.Run("CMAINT alone is not maintenance", func(t *testing.T) {
		states, err := parseRuntimeServerState("1\n"+stateHeader+"\n"+stateRow("SRV_1", "4")+"\n", "be", []string{"SRV_1"})
		require.NoError(t, err)
		assert.Equal(t, runtimeServerState{AdminState: "ready"}, states["SRV_1"])
	})

	t.Run("drain is reported as such", func(t *testing.T) {
		states, err := parseRuntimeServerState("1\n"+stateHeader+"\n"+stateRow("SRV_1", "8")+"\n", "be", []string{"SRV_1"})
		require.NoError(t, err)
		assert.Equal(t, runtimeServerState{AdminState: "drain"}, states["SRV_1"])
	})

	t.Run("a malformed table proves nothing", func(t *testing.T) {
		for name, table := range map[string]string{
			"missing version": "be_id be_name\n",
			"short header":    "1\n# be_id be_name\n",
			"short row":       "1\n" + stateHeader + "\n1 be 2 SRV_1\n",
			"wrong backend":   "1\n" + stateHeader + "\n1 other 2 SRV_1 10.0.0.1 2 0 1 1 0 0 0 0 0 0 0 0 - 8080 - 0 0 - - -\n",
			"bad admin":       "1\n" + stateHeader + "\n1 be 2 SRV_1 10.0.0.1 2 x 1 1 0 0 0 0 0 0 0 0 - 8080 - 0 0 - - -\n",
			"duplicate":       "1\n" + stateHeader + "\n" + stateRow("SRV_1", "0") + "\n" + stateRow("SRV_1", "0") + "\n",
		} {
			t.Run(name, func(t *testing.T) {
				_, err := parseRuntimeServerState(table, "be", []string{"SRV_1"})
				assert.Error(t, err)
			})
		}
	})
}
