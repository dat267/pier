package coding

import (
	"context"
	"slices"
	"testing"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Steering queued while streaming is built with BLOCK content (queuedUserMessage):
// the dequeue-removal hook must match those messages too, not just
// Text-content ones, or the dock banner keeps showing the steered message
// after it is pushed into the transcript.
// Pinned pi v1.4.0 packages/coding-agent/src/core/agent-session.ts removes
// queued display text with Array.splice, releasing the string from the queue.
func TestQueueDisplayRemovalReleasesMessageString(t *testing.T) {
	const steering = "sensitive steered prompt"
	const followUp = "sensitive follow-up prompt"
	session := &AgentSession{
		steeringMessages: []string{steering},
		followUpMessages: []string{followUp},
	}

	session.handleAgentEvent(&agent.AgentEvent{
		Type: agent.MessageStart,
		Message: &ai.UserMessage{
			Content: ai.StringOrBlocks{Text: steering},
		},
	})
	if retained := session.steeringMessages[:cap(session.steeringMessages)]; retained[0] != "" {
		t.Fatal("removed steering prompt remains retained in queue capacity")
	}

	session.handleAgentEvent(&agent.AgentEvent{
		Type: agent.MessageStart,
		Message: &ai.UserMessage{
			Content: ai.StringOrBlocks{Text: followUp},
		},
	})
	if retained := session.followUpMessages[:cap(session.followUpMessages)]; retained[0] != "" {
		t.Fatal("removed follow-up prompt remains retained in queue capacity")
	}
}

func TestSteerBlockContentRemovedOnMessageStart(t *testing.T) {
	dir := t.TempDir()
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "mock", API: "openai-responses", Provider: "openai", ContextWindow: 200000},
		StreamFn: mockSessionStreamFn(createAssistantMessageT("r1"), createAssistantMessageT("r2")),
		Sessions: NewSessionManager(dir, &SessionManagerOptions{SessionDir: dir}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	var queueUpdates [][]string
	session.Subscribe(func(event *SessionEvent) {
		if event.Type == SessionQueueUpdate {
			queueUpdates = append(queueUpdates, slices.Clone(event.Steering))
		}
	})

	// What queuedUserMessage builds: block content, Text empty.
	session.Steer(&ai.UserMessage{Content: ai.StringOrBlocks{Blocks: ai.ContentList{ai.TextContent{Text: "steered blocks"}}}})
	if got := session.GetSteeringMessages(); len(got) != 1 || got[0] != "steered blocks" {
		t.Fatalf("queued = %v", got)
	}

	if err := session.PromptText(context.Background(), "start"); err != nil {
		t.Fatal(err)
	}
	if len(session.steeringMessages) != 0 {
		t.Fatalf("steering display queue = %v", session.steeringMessages)
	}
	if len(queueUpdates) != 2 || !slices.Equal(queueUpdates[0], []string{"steered blocks"}) || len(queueUpdates[1]) != 0 {
		t.Fatalf("queue updates = %v, want [steered blocks] then empty", queueUpdates)
	}
}
