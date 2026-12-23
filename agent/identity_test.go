package agent

import (
	"context"
	"testing"

	"github.com/dat267/pier/ai"
)

// Reference: pi v1.4.0 agent.ts stores runtimeOptions.identity and snapshots
// the current public identity into the next loop configuration; pi v1.11.0
// ad224e730/aaf8155f3 defaults the client token to pi-agent-core.
func TestAgentIdentityOverrides(t *testing.T) {
	initial := &ai.ClientIdentity{UserAgent: "short", Version: "9"}
	var captured *ai.ClientIdentity
	mock, _ := mockStreamFn()
	a, err := NewAgent(&AgentOptions{
		Identity: initial,
		StreamFn: func(model *ai.Model, transcript ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			captured = options.Identity
			return mock(model, transcript, options)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.PromptText(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if captured == nil || captured.UserAgent != "short" || captured.Version != "9" || captured.Client != "pi-agent-core" || !captured.ClientSet || captured.Attribution != ai.PIAttribution {
		t.Fatalf("initial identity = %+v", captured)
	}
	a.Identity = &ai.ClientIdentity{UserAgent: "detailed", AttributionSet: true}
	if err := a.PromptText(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if captured == nil || captured.UserAgent != "detailed" || captured.Client != "pi-agent-core" || captured.Attribution != nil || !captured.AttributionSet {
		t.Fatalf("updated identity = %+v", captured)
	}
	if initial.Attribution != nil || initial.UserAgent != "short" || initial.Client != "" {
		t.Fatal("agent mutated the caller's identity")
	}
}

// Reference: pi v1.4.0 agent-loop.ts streamAssistantResponse and
// DEFAULT_AGENT_IDENTITY (adc5fa9f8/04a93bad8). An agent attributes requests
// to pi by default, while an explicit null override turns attribution off.
// pi v1.11.0 aaf8155f3 adds the default pi-agent-core client token.
func TestAgentLoopIdentity(t *testing.T) {
	for _, tc := range []struct {
		name            string
		identity        *ai.ClientIdentity
		wantAttribution *ai.ClientAttribution
		wantClient      string
	}{
		{"default", nil, ai.PIAttribution, "pi-agent-core"},
		{"version override", &ai.ClientIdentity{Version: "9.9.9"}, ai.PIAttribution, "pi-agent-core"},
		{"disabled", &ai.ClientIdentity{UserAgent: "short", AttributionSet: true}, nil, "pi-agent-core"},
		{"client override", &ai.ClientIdentity{Client: "pi-coding-agent", ClientSet: true}, ai.PIAttribution, "pi-coding-agent"},
		{"client disabled", &ai.ClientIdentity{ClientSet: true}, ai.PIAttribution, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured *ai.ClientIdentity
			mock, _ := mockStreamFn()
			streamFn := func(model *ai.Model, transcript ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
				captured = options.Identity
				return mock(model, transcript, options)
			}
			config := &AgentLoopConfig{Model: createModel(),
				Identity: tc.identity}
			drainAgentStream(t, AgentLoop(nil, []ai.Message{createUserMessage("hello")}, AgentContext{}, config, streamFn))
			if captured == nil || captured.Attribution != tc.wantAttribution || captured.Client != tc.wantClient {
				t.Fatalf("identity = %+v", captured)
			}
			if tc.identity != nil && (captured.Version != tc.identity.Version || captured.UserAgent != tc.identity.UserAgent) {
				t.Fatalf("identity override was dropped: %+v", captured)
			}
			if config.Identity != tc.identity {
				t.Fatal("loop changed the caller's identity")
			}
		})
	}
}
