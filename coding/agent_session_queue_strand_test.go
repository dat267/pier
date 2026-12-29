package coding

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// A prompt queued as a follow-up or a steer while a run is ending is either
// delivered by that run or starts its own; it is never left queued once the
// session settles. Upstream prompt() (core/agent-session.ts, pi v1.5.2
// b4afdddf) checks isStreaming and queues in one step on its event loop, and
// the agent drains its queues before the run ends, so an accepted message
// always runs.
func TestPromptQueuedAsARunEndsIsNotStranded(t *testing.T) {
	for _, behavior := range []string{"followUp", "steer"} {
		t.Run(behavior, func(t *testing.T) {
			t.Parallel()
			session := newJitteredSession(t)
			defer session.Dispose()

			const rounds, queuedPerRound = 60, 3
			for round := range rounds {
				var accepted atomic.Int32
				var group sync.WaitGroup
				group.Go(func() { _ = session.Prompt(context.Background(), fmt.Sprintf("prompt %d", round), nil) })
				for index := range queuedPerRound {
					group.Go(func() {
						// Spread over the run and past its end, so some land in the
						// stretch between the run's last queue check and its end.
						time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond)
						text := fmt.Sprintf("queued %d-%d", round, index)
						if session.Prompt(context.Background(), text, &PromptOptions{StreamingBehavior: behavior}) == nil {
							accepted.Add(1)
						}
					})
				}
				group.Wait()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := session.WaitForIdle(ctx)
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				if session.Agent.HasQueuedMessages() {
					t.Fatalf("round %d: a message is still queued after the session settled (steering %v, follow-up %v)",
						round, session.GetSteeringMessages(), session.GetFollowUpMessages())
				}
				delivered := 0
				for _, message := range session.Agent.State().Messages {
					if user, ok := message.(*ai.UserMessage); ok && strings.HasPrefix(contentTextJoinedNoSep(user.Content), fmt.Sprintf("queued %d-", round)) {
						delivered++
					}
				}
				if delivered != int(accepted.Load()) {
					t.Fatalf("round %d: %d of %d accepted prompts reached the transcript", round, delivered, accepted.Load())
				}
			}
		})
	}
}

// A prompt given a streaming behavior is never refused: upstream prompt()
// queues it while streaming and otherwise starts the run (core/agent-session.ts,
// pi v1.5.2 b4afdddf). When the session is idle at the check but another
// caller's run starts before this prompt's own, the prompt queues behind that
// run instead of failing with "already processing" (D438).
func TestPromptWithABehaviorQueuesWhenAnotherRunStartsFirst(t *testing.T) {
	model := &ai.Model{ID: "fixture", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000, MaxTokens: 128}
	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{Cwd: dir, Sessions: manager, Model: model, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	for round := range 200 {
		// A next-turn message rides with whichever prompt starts a run; one the
		// losing prompt took goes back for the next prompt, never lost.
		nextTurn := fmt.Sprintf("next turn %d", round)
		session.QueueNextTurnMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: nextTurn}})
		var group sync.WaitGroup
		var refused error
		group.Go(func() { _ = session.Prompt(context.Background(), fmt.Sprintf("starter %d", round), nil) })
		group.Go(func() {
			time.Sleep(time.Duration(rand.IntN(100)) * time.Microsecond)
			refused = session.Prompt(context.Background(), fmt.Sprintf("queued %d", round), &PromptOptions{StreamingBehavior: []string{"steer", "followUp"}[round%2]})
		})
		group.Wait()
		if refused != nil {
			t.Fatalf("round %d: the prompt with a behavior was refused: %v", round, refused)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := session.WaitForIdle(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		seen := len(session.takePendingNextTurnMessages())
		for _, message := range session.Agent.State().Messages {
			if user, ok := message.(*ai.UserMessage); ok && contentTextJoinedNoSep(user.Content) == nextTurn {
				seen++
			}
		}
		if seen != 1 {
			t.Fatalf("round %d: the next-turn message was seen %d times", round, seen)
		}
	}
}

// TestPostRunContinuesAQueuedMessageWithoutAnAssistantReply pins D774. The
// reference's _handlePostAgentRun returns `this.agent.hasQueuedMessages()` when
// the run left no assistant message (core/agent-session.ts:2069), so a follow-up
// queued by an agent_end listener still runs. The port returned nil there, ending
// the loop with the message still queued; `Agent.HasQueuedMessages` had no
// production caller, having been ported for exactly this site.
func TestPostRunContinuesAQueuedMessageWithoutAnAssistantReply(t *testing.T) {
	session := newJitteredSession(t)
	defer session.Dispose()

	// A run that ended after the user message but before any assistant reply: the
	// post-run loop sees a nil message and must still continue for the queued
	// follow-up.
	// One completed prompt gives the agent history to continue from, without an
	// assistant message still pending for the post-run loop.
	if err := session.Prompt(context.Background(), "earlier prompt", nil); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	session.lastAssistantMessage = nil
	session.Agent.FollowUp(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "queued while ending"}})
	if !session.Agent.HasQueuedMessages() {
		t.Fatal("precondition: the follow-up must be queued")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := session.runPostRunLoop(ctx)
	cancel()
	if err != nil {
		t.Fatalf("runPostRunLoop: %v", err)
	}
	if session.Agent.HasQueuedMessages() {
		t.Fatal("the queued follow-up survived the post-run loop; upstream continues the agent instead")
	}
}
