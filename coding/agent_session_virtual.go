package coding

import (
	"bytes"
	"context"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Port of the virtual-selection branch of pi v1.5.2 (b4afdddf)
// core/agent-session.ts prepareRequest: the run keeps the virtual model as its
// selection, and each request is routed to a physical model for that request
// only. Router state that changes lands on the session branch as a
// pi.virtual-model-state custom entry, which the next request reads back.

// prepareVirtualRequest routes one request of a virtual selection. It returns
// nil for a physical selection, which leaves the request untouched.
func (s *AgentSession) prepareVirtualRequest(ctx context.Context, request *agent.PrepareRequestContext) (*agent.AgentRequestUpdate, error) {
	if s == nil || request == nil {
		return nil, nil
	}
	// The recorded retry failure belongs to the request that follows the retry
	// preparation, whatever kind of selection it uses: a physical request consumes
	// it, so a later virtual selection cannot report a stale retry.
	failure := s.takeRouteFailure()
	if !IsVirtualModel(request.Model) {
		return nil, nil
	}
	runtime := s.modelRuntime()
	if runtime == nil {
		return nil, nil
	}
	model := request.Model
	messages := s.convertToLlm(request.Context.Messages)
	reason := "continuation"
	switch {
	case failure != nil:
		reason = "retry"
	case hasUserTurnAfterLastAssistant(messages):
		// Only messages the user wrote start a turn; extension messages can
		// follow them.
		reason = "user"
	}
	state, _ := GetVirtualModelState(s.Sessions.GetBranch(""), model.Provider, model.ID)
	route, err := runtime.ResolveVirtualModel(model, messages, VirtualModelResolveOptions{
		Reason:        reason,
		ThinkingLevel: request.ThinkingLevel,
		Failed:        failure,
		State:         state,
		Signal:        ctx,
	})
	if err != nil {
		return nil, err
	}
	if len(route.State) > 0 && !bytes.Equal(route.State, state) {
		data, marshalErr := ai.MarshalJSON(VirtualModelStateData{
			Provider: model.Provider, ModelID: model.ID, State: route.State,
		})
		if marshalErr == nil {
			if id := s.Sessions.AppendCustomEntry(VirtualModelStateEntry, data); id != "" {
				if entry := s.Sessions.GetEntry(id); entry != nil {
					s.emit(&SessionEvent{Type: SessionEntryAppended, Entry: entry})
				}
			}
		}
	}
	update := &agent.AgentRequestUpdate{
		RequestModel:            route.Model,
		RequestThinkingLevel:    route.ThinkingLevel,
		HasRequestThinkingLevel: true,
	}
	// The route stands: the router already decided this request. A virtual
	// selection has no window of its own, so the threshold is checked here
	// against the model the request is routed to (agent-session.ts v1.7.0
	// _installAgentRequestProjection, _exceedsCompactionThreshold(route.model)),
	// and the request goes out over the compacted context.
	if s.exceedsCompactionThreshold(route.Model) {
		if _, err := s.RunAutoCompaction(ctx, CompactionThreshold, false); err != nil {
			return nil, err
		}
		rebuilt := request.Context
		rebuilt.Messages = s.Agent.State().Messages
		update.Context = &rebuilt
	}
	return update, nil
}

// exceedsCompactionThreshold reports whether the projected context crosses the
// compaction threshold of model (upstream _exceedsCompactionThreshold).
func (s *AgentSession) exceedsCompactionThreshold(model *ai.Model) bool {
	settings, enabled := s.compactionSettings()
	if !enabled || model == nil || model.ContextWindow <= 0 {
		return false
	}
	return ShouldCompact(int64(s.Sessions.ProjectedContextEstimate().Tokens), model.ContextWindow, settings)
}

// hasUserTurnAfterLastAssistant reports whether the conversation's last turn
// starts with a user message, which is upstream's userTurn test.
func hasUserTurnAfterLastAssistant(messages []ai.Message) bool {
	lastAssistant := -1
	for index, message := range messages {
		if _, ok := message.(*ai.AssistantMessage); ok {
			lastAssistant = index
		}
	}
	for _, message := range messages[lastAssistant+1:] {
		if _, ok := message.(*ai.UserMessage); ok {
			return true
		}
	}
	return false
}

// modelRuntime returns the configured runtime, if any.
func (s *AgentSession) modelRuntime() *ModelRuntime {
	if s.control == nil {
		return nil
	}
	return s.control.ModelRuntime
}

// setRouteFailure records the response a retry replaces, so the next routed
// request reports reason "retry" with the failed model.
func (s *AgentSession) setRouteFailure(message *ai.AssistantMessage) {
	s.mu.Lock()
	s.routeFailure = message
	s.mu.Unlock()
}

// takeRouteFailure reads and clears the recorded failure.
func (s *AgentSession) takeRouteFailure() *ai.AssistantMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	failure := s.routeFailure
	s.routeFailure = nil
	return failure
}

// routeSummaryModel routes a virtual selection for a summary request, which
// upstream routes with reason "direct" and no stored state. It returns the model
// and level to use, unchanged for a physical selection.
func (s *AgentSession) routeSummaryModel(ctx context.Context, model *ai.Model, level string) (*ai.Model, string, error) {
	if !IsVirtualModel(model) {
		return model, level, nil
	}
	runtime := s.modelRuntime()
	if runtime == nil {
		return model, level, nil
	}
	route, err := runtime.ResolveVirtualModel(model, s.convertToLlm(s.Agent.State().Messages), VirtualModelResolveOptions{
		Reason: "direct", ThinkingLevel: level, Signal: ctx,
	})
	if err != nil {
		return nil, "", err
	}
	return route.Model, route.ThinkingLevel, nil
}
