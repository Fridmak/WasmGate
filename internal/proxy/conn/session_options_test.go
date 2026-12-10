package conn

import (
	"testing"

	"wasmgate/internal/config"
	pruntime "wasmgate/internal/proxy/runtime"
	"wasmgate/internal/proxy/session"
)

// TestSessionOptionsHoldback pins the pipeline-to-session holdback mapping.
func TestSessionOptionsHoldback(t *testing.T) {
	for _, hold := range []int{0, 1, session.MaxHoldback} {
		rl := pruntime.ResolvedListener{
			Cfg: config.ListenerConfig{Plugin: config.PluginConfig{
				BodyPolicy:     config.BodyPolicyRequest,
				HeadPolicy:     config.HeadPolicyEach,
				MutationPolicy: config.MutationPolicyRedact,
			}},
			Pipeline: pruntime.PluginPipeline{Holdback: hold, HeadPolicy: session.HeadEach},
		}
		o := sessionOptions(rl)
		if o.Holdback != hold {
			t.Fatalf("holdback = %d, want %d", o.Holdback, hold)
		}
	}
}

// TestSessionOptionsHeaderOps pins the pipeline-to-session header-ops mapping.
// The session refuses header ops without head_policy each, so the pipeline
// value is copied without further resolution.
func TestSessionOptionsHeaderOps(t *testing.T) {
	for _, on := range []bool{false, true} {
		rl := pruntime.ResolvedListener{
			Cfg: config.ListenerConfig{Plugin: config.PluginConfig{
				BodyPolicy: config.BodyPolicyRequest,
				HeadPolicy: config.HeadPolicyEach,
			}},
			Pipeline: pruntime.PluginPipeline{HeadPolicy: session.HeadEach, HeaderOps: on},
		}
		if got := sessionOptions(rl).HeaderOps; got != on {
			t.Fatalf("header ops = %v, want %v", got, on)
		}
	}
}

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
