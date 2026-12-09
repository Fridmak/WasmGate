package conn

import (
	"testing"

	"wasmgate/internal/config"
	pruntime "wasmgate/internal/proxy/runtime"
	"wasmgate/internal/proxy/session"
)

// TestSessionOptionsMutation pins the config-to-session mutation mapping. The
// body policy is present in every case because both replace and redact require
// it.
func TestSessionOptionsMutation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy string
		want   session.MutationMode
	}{
		{name: "default", policy: "", want: session.MutationNone},
		{name: "none", policy: config.MutationPolicyNone, want: session.MutationNone},
		{name: "replace", policy: config.MutationPolicyReplace, want: session.MutationReplace},
		{name: "redact", policy: config.MutationPolicyRedact, want: session.MutationRedact},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rl := pruntime.ResolvedListener{Cfg: config.ListenerConfig{Plugin: config.PluginConfig{
				BodyPolicy:     config.BodyPolicyBoth,
				MutationPolicy: tc.policy,
			}}}
			o := sessionOptions(rl)
			if o.Mutation != tc.want {
				t.Fatalf("mutation = %d, want %d", o.Mutation, tc.want)
			}
			if o.Body != session.BodyBoth {
				t.Fatalf("body = %d, want both", o.Body)
			}
		})
	}
}
