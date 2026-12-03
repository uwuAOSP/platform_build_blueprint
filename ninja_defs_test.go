//
// SPDX-FileCopyrightText: The uwuAOSP Project
// SPDX-License-Identifier: Apache-2.0
//

package blueprint

import "testing"

type remoteRuleTestConfig struct {
	useRBE bool
}

func (c remoteRuleTestConfig) IsActionSandboxedBuild() bool {
	return false
}

func (c remoteRuleTestConfig) UsesExtraDevBuildRbeActions() bool {
	return false
}

func (c remoteRuleTestConfig) UseRBE() bool {
	return c.useRBE
}

func TestParseRuleParamsRemoteVariablesRequireRBE(t *testing.T) {
	for _, tc := range []struct {
		name   string
		useRBE bool
		want   bool
	}{
		{name: "RBE disabled", useRBE: false, want: false},
		{name: "RBE enabled", useRBE: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := &RuleParams{
				Command:        "true",
				Remote:         RemoteEnabled,
				RemotePlatform: RemotePlatformDefault,
			}
			def, err := parseRuleParams(remoteRuleTestConfig{useRBE: tc.useRBE}, nil, params)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := def.Variables["remote_enabled"]; ok != tc.want {
				t.Errorf("remote_enabled present = %v, want %v", ok, tc.want)
			}
			if def.Remote != tc.want {
				t.Errorf("Remote = %v, want %v", def.Remote, tc.want)
			}
		})
	}
}
