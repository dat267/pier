package goal

import (
	"strings"
	"testing"
	"time"
)

// Mirrors ~/.pi/agent/extensions/goal/machine.test.ts.

func (c *fakeClock) now() time.Time { return time.UnixMilli(c.ms) }

func findContinue(result DispatchResult) *ContinueRoundEffect {
	for _, effect := range result.Effects {
		if round, ok := effect.(ContinueRoundEffect); ok {
			copied := round
			return &copied
		}
	}
	return nil
}

func TestAgentEndAdmitsTheCreatingRun(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it"})
	result := m.Dispatch(AgentEndEvent{})
	if findAppend(result, GoalTurnType) == nil {
		t.Fatal("expected turn admission entry")
	}
	if m.Snapshot().Goal.TurnsStarted != 1 {
		t.Fatalf("turnsStarted=%d", m.Snapshot().Goal.TurnsStarted)
	}
}

func TestCompletedGoalAdmitsNoRounds(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it"})
	m.Dispatch(GoalUpdateEvent{GoalID: m.Snapshot().Goal.ID, Revision: 1, Action: "complete"})
	result := m.Dispatch(AgentEndEvent{})
	if findAppend(result, GoalTurnType) != nil {
		t.Fatal("completed goal must not admit rounds")
	}
	if m.Snapshot().Goal.TurnsStarted != 0 {
		t.Fatalf("turnsStarted=%d", m.Snapshot().Goal.TurnsStarted)
	}
}

func TestPendingTurnAdmitsAndClearsReservation(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{Entries: []CustomEntry{makeChangeEntry(OpCreate, nil)}})
	m.Dispatch(GoalResumeEvent{})
	if m.Snapshot().PendingTurn == nil || *m.Snapshot().PendingTurn != 1 {
		t.Fatalf("pendingTurn=%v", m.Snapshot().PendingTurn)
	}
	result := m.Dispatch(AgentEndEvent{})
	if findAppend(result, GoalTurnType) == nil {
		t.Fatal("expected turn admission entry")
	}
	if m.Snapshot().PendingTurn != nil || m.Snapshot().Goal.TurnsStarted != 1 {
		t.Fatalf("unexpected snapshot: %+v", m.Snapshot())
	}
}

func TestAbortedGoalAttemptPauses(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{Entries: []CustomEntry{makeChangeEntry(OpCreate, nil)}})
	m.Dispatch(GoalResumeEvent{})
	result := m.Dispatch(AgentEndEvent{Aborted: true})
	pause := findAppend(result, GoalCustomType)
	if pause == nil || pause.Data.(GoalChangeEntry).Operation != OpPause {
		t.Fatalf("expected pause entry: %+v", result.Effects)
	}
	if m.Snapshot().Goal.Phase != PhasePaused || m.Snapshot().Armed {
		t.Fatalf("unexpected snapshot: %+v", m.Snapshot())
	}
	requirePausedMessage(t, result)
	notify := findNotify(result)
	if notify == nil || notify.Level != "warning" || !strings.Contains(notify.Message, "cancelled") {
		t.Fatalf("expected pause notify: %+v", result.Effects)
	}
}

func TestAbortedNonAttemptDisarmsOnly(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{Entries: []CustomEntry{makeChangeEntry(OpCreate, nil)}})
	result := m.Dispatch(AgentEndEvent{Aborted: true})
	if findAppend(result, "") != nil {
		t.Fatal("no entry expected")
	}
	if m.Snapshot().Armed {
		t.Fatal("expected disarmed")
	}
}

func TestBeforeSettleContinuesAnArmedGoal(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{Entries: []CustomEntry{makeChangeEntry(OpCreate, nil)}})
	m.Dispatch(GoalResumeEvent{})
	m.Dispatch(AgentEndEvent{})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed"})
	round := findContinue(result)
	if !result.Continue || round == nil || !strings.Contains(round.Content, "<goal_round>") {
		t.Fatalf("unexpected result: %+v", result)
	}
	if m.Snapshot().PendingTurn == nil || *m.Snapshot().PendingTurn != 2 {
		t.Fatalf("pendingTurn=%v", m.Snapshot().PendingTurn)
	}
}

func TestBeforeSettleProviderErrorPauses(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{Entries: []CustomEntry{makeChangeEntry(OpCreate, nil)}})
	m.Dispatch(GoalResumeEvent{})
	m.Dispatch(AgentEndEvent{})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "error"})
	if result.Continue {
		t.Fatal("an error must not continue")
	}
	if m.Snapshot().Goal.Phase != PhasePaused || m.Snapshot().Goal.BlockedReason.Code != "run-error" || m.Snapshot().PendingTurn != nil {
		t.Fatalf("unexpected snapshot: %+v", m.Snapshot())
	}
	requirePausedMessage(t, result)
	notify := findNotify(result)
	if notify == nil || notify.Level != "warning" || !strings.Contains(notify.Message, "Goal paused") {
		t.Fatalf("expected pause notify: %+v", result.Effects)
	}
}

// A retryable failure does not pause the goal and does not reserve a round:
// the session's retry continues the same round, so re-reserving here would
// queue a duplicate round prompt per attempt.
func TestBeforeSettleRetryingKeepsTheGoalActive(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it"})
	m.Dispatch(AgentEndEvent{})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "retrying"})
	if result.Continue || len(result.Effects) != 0 || result.Reply != nil {
		t.Fatalf("a retry must not continue or emit effects: %+v", result)
	}
	if m.Snapshot().Goal.Phase != PhaseActive || !m.Snapshot().Armed || m.Snapshot().PendingTurn != nil {
		t.Fatalf("a retry must leave the goal armed and active: %+v", m.Snapshot())
	}
}

func TestBeforeSettleAbortDurablyPauses(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it"})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "aborted"})
	if result.Continue {
		t.Fatal("an abort must not continue")
	}
	if m.Snapshot().Goal.Phase != PhasePaused || m.Snapshot().Goal.BlockedReason.Code != "cancelled" {
		t.Fatalf("unexpected snapshot: %+v", m.Snapshot())
	}
	requirePausedMessage(t, result)
	notify := findNotify(result)
	if notify == nil || notify.Level != "warning" || !strings.Contains(notify.Message, "cancelled") {
		t.Fatalf("expected pause notify: %+v", result.Effects)
	}
}

func TestDisarmedGoalsDoNotContinue(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{Entries: []CustomEntry{makeChangeEntry(OpCreate, nil)}})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed"})
	if result.Continue || findContinue(result) != nil {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestBudgetTimePausesBeforeContinuation(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it", Budget: &GoalBudget{TimeLimitMs: new(int64(1000))}})
	now := m.Snapshot().Goal.CreatedAt + 1000
	settle := m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed", Now: now, HasNow: true})
	if settle.Continue || m.Snapshot().Goal.BlockedReason.Code != "budget-time" {
		t.Fatalf("unexpected result: %+v snapshot=%+v", settle, m.Snapshot())
	}
	requirePausedMessage(t, settle)
}

func TestBudgetExhaustedCannotResume(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it", Budget: &GoalBudget{TokenLimit: new(int64(10))}})
	m.Dispatch(AgentEndEvent{Usage: &GoalUsage{Tokens: 10}})
	m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed"})
	resumed := m.Dispatch(GoalResumeEvent{})
	if !resumed.IsError || !strings.Contains(replyOf(resumed), "Token limit reached") {
		t.Fatalf("unexpected result: %+v", resumed)
	}
	if findSendMessage(resumed) != nil {
		t.Fatal("resume must not queue a round")
	}
}

func TestBudgetCostPausesBeforeContinuation(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it", Budget: &GoalBudget{TimeLimitMs: new(int64(60_000)), CostLimitUsd: new(0.5)}})
	m.Dispatch(AgentEndEvent{Usage: &GoalUsage{Tokens: 20, CostUsd: 0.5}})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed"})
	if result.Continue || m.Snapshot().Goal.BlockedReason.Code != "budget-cost" {
		t.Fatalf("unexpected result: %+v snapshot=%+v", result, m.Snapshot())
	}
	requirePausedMessage(t, result)
}

// Budget exhaustion pauses even when the provider failure would be retried.
func TestBudgetTokensPausesAndKeepsUsage(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "ship it", Budget: &GoalBudget{TimeLimitMs: new(int64(60_000)), TokenLimit: new(int64(100))}})
	m.Dispatch(AgentEndEvent{Usage: &GoalUsage{Tokens: 100, CostUsd: 0.02}})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "retrying"})
	if result.Continue || m.Snapshot().Goal.Phase != PhasePaused || m.Snapshot().Goal.BlockedReason.Code != "budget-tokens" {
		t.Fatalf("unexpected result: %+v snapshot=%+v", result, m.Snapshot())
	}
	if m.Snapshot().Goal.UsedTokens != 100 || findAppend(result, "") == nil {
		t.Fatalf("unexpected usage/effects: %+v", result)
	}
	requirePausedMessage(t, result)
}

func TestBeforeSettlePendingMessagesSuppressContinuation(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "do it"})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed", HasPendingMessages: true})
	if result.Continue || m.Snapshot().PendingTurn != nil {
		t.Fatalf("unexpected result: %+v snapshot=%+v", result, m.Snapshot())
	}
}

func TestBeforeSettleWithoutPendingMessagesContinues(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalCreateEvent{Objective: "do it"})
	result := m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed", HasPendingMessages: false})
	if !result.Continue || findContinue(result) == nil {
		t.Fatalf("unexpected result: %+v", result)
	}
}

// TestSnapshotIsolationFromCallerWrites: Snapshot handed out the machine's own
// Budget and BlockedReason, and the divider reads it on every render frame
// (customeditor.go GoalActive), so a caller writing through the result mutated
// the live goal and the tampered value reached the persisted entry and the
// model-visible payload. Reference: the builtin goal re-port (D223), D622.
func TestSnapshotIsolationFromCallerWrites(t *testing.T) {
	m, clock := testMachine()
	tokenLimit := int64(500)
	m.Dispatch(GoalCreateEvent{Objective: "do it", Budget: &GoalBudget{TokenLimit: &tokenLimit}})
	clock.ms += 10
	m.Dispatch(GoalPauseEvent{})

	snapshot := m.Snapshot()
	if snapshot.Goal.Budget == nil || snapshot.Goal.BlockedReason == nil {
		t.Fatalf("expected a budgeted, paused goal: %+v", snapshot.Goal)
	}
	*snapshot.Goal.Budget.TokenLimit = 999999
	*snapshot.Goal.BlockedReason = BlockedReason{Code: "tampered", Message: "tampered"}

	live := m.Snapshot()
	if got := *live.Goal.Budget.TokenLimit; got != 500 {
		t.Fatalf("caller write reached the machine's budget: tokenLimit = %d, want 500", got)
	}
	if got := *live.Goal.BlockedReason; got.Code != "human-paused" {
		t.Fatalf("caller write reached the machine's stop reason: %+v", got)
	}
}

// Snapshot copies the pending turn it exposes so a caller cannot rewrite the
// machine's reservation through the returned pointer.
func TestSnapshotPendingTurnIsIsolatedFromCallerWrites(t *testing.T) {
	m, _ := testMachine()
	m.Dispatch(SessionStartEvent{})
	m.Dispatch(GoalSetEvent{Objective: "ship it"})
	snapshot := m.Snapshot()
	if snapshot.PendingTurn == nil || *snapshot.PendingTurn != 1 {
		t.Fatalf("pending turn = %v, want 1", snapshot.PendingTurn)
	}
	*snapshot.PendingTurn = 99
	if live := m.Snapshot(); live.PendingTurn == nil || *live.PendingTurn != 1 {
		t.Fatalf("caller write reached the machine's pending turn: %v", live.PendingTurn)
	}
}

// A rejected mutation must leave arming and pending state untouched. Clock skew
// makes the durable timestamp validation reject the commit after the machine
// has already changed its in-memory state in these paths.
func TestFailedGoalCommitPreservesMachineState(t *testing.T) {
	t.Run("pause", func(t *testing.T) {
		m, clock := testMachine()
		m.Dispatch(SessionStartEvent{})
		m.Dispatch(GoalSetEvent{Objective: "ship it"})
		clock.ms--
		result := m.Dispatch(GoalPauseEvent{})
		if !result.IsError {
			t.Fatalf("pause should be rejected: %+v", result)
		}
		snapshot := m.Snapshot()
		if snapshot.Goal.Phase != PhaseActive || !snapshot.Armed ||
			snapshot.PendingTurn == nil || *snapshot.PendingTurn != 1 {
			t.Fatalf("failed pause changed state: %+v pending=%v", snapshot, snapshot.PendingTurn)
		}
	})
	t.Run("complete", func(t *testing.T) {
		m, clock := testMachine()
		m.Dispatch(SessionStartEvent{})
		m.Dispatch(GoalSetEvent{Objective: "ship it"})
		ref := m.Snapshot().Goal
		clock.ms--
		result := m.Dispatch(GoalUpdateEvent{GoalID: ref.ID, Revision: ref.Revision, Action: "complete"})
		if !result.IsError {
			t.Fatalf("complete should be rejected: %+v", result)
		}
		snapshot := m.Snapshot()
		if snapshot.Goal.Phase != PhaseActive || !snapshot.Armed ||
			snapshot.PendingTurn == nil || *snapshot.PendingTurn != 1 {
			t.Fatalf("failed complete changed state: %+v pending=%v", snapshot, snapshot.PendingTurn)
		}
	})
	t.Run("create over completed", func(t *testing.T) {
		past := t0 - 10_000
		g := createTestGoal("old", past, nil)
		done := g
		done.Phase, done.Revision, done.UpdatedAt = PhaseComplete, 2, past+1
		m, clock := testMachine()
		clock.ms = past + 2
		m.Dispatch(SessionStartEvent{Entries: []CustomEntry{
			changeEntry(OpCreate, &g, past, nil),
			changeEntry(OpComplete, &done, past+1, nil),
		}})
		clock.ms = past
		result := m.Dispatch(GoalCreateEvent{Objective: "fresh"})
		if !result.IsError {
			t.Fatalf("create should be rejected: %+v", result)
		}
		snapshot := m.Snapshot()
		if snapshot.Goal == nil || snapshot.Goal.Phase != PhaseComplete || snapshot.Armed || m.createdThisRun {
			t.Fatalf("failed create changed state: armed=%v created=%v goal=%+v", snapshot.Armed, m.createdThisRun, snapshot.Goal)
		}
	})
}

// Replacing a live goal with an invalid budget must reject the new goal before
// tombstoning the existing one, otherwise the durable clear is emitted and the
// in-memory goal disappears even though the call reports an error.
func TestInvalidReplacementBudgetPreservesLiveGoal(t *testing.T) {
	m := armedMachine(t)
	before := *m.Snapshot().Goal
	result := m.Dispatch(GoalAgentSetEvent{
		Objective: "second",
		Budget:    &GoalBudget{TokenLimit: new(int64(0))},
	})
	if !result.IsError || !strings.Contains(replyOf(result), "invalid goal budget") {
		t.Fatalf("result = %+v, want invalid budget error", result)
	}
	if findAppend(result, GoalCustomType) != nil {
		t.Fatalf("rejected replacement emitted durable entries: %+v", result.Effects)
	}
	snapshot := m.Snapshot()
	if snapshot.Goal == nil || snapshot.Goal.ID != before.ID || !snapshot.Armed {
		t.Fatalf("rejected replacement changed live goal: %+v", snapshot)
	}
}

// Stopping a goal clears its pending turn reservation. Otherwise the following
// agent_end counts a round for a goal that is already paused or blocked.
func TestStoppingAGoalClearsPendingTurn(t *testing.T) {
	t.Run("pause", func(t *testing.T) {
		m, _ := testMachine()
		m.Dispatch(SessionStartEvent{})
		m.Dispatch(GoalSetEvent{Objective: "ship it"})
		if result := m.Dispatch(GoalPauseEvent{}); result.IsError {
			t.Fatalf("pause failed: %s", replyOf(result))
		}
		if snapshot := m.Snapshot(); snapshot.PendingTurn != nil {
			t.Fatalf("paused goal kept pending turn %d", *snapshot.PendingTurn)
		}
		end := m.Dispatch(AgentEndEvent{Usage: &GoalUsage{Tokens: 50}})
		if findAppend(end, GoalTurnType) != nil {
			t.Fatalf("paused goal admitted a round: %+v", end.Effects)
		}
		if got := m.Snapshot().Goal.TurnsStarted; got != 0 {
			t.Fatalf("paused goal turnsStarted = %d, want 0", got)
		}
	})
	t.Run("blocked", func(t *testing.T) {
		m := armedMachine(t)
		for range 3 {
			m.Dispatch(AgentEndEvent{})
			m.Dispatch(AgentBeforeSettleEvent{Outcome: "completed"})
		}
		ref := m.Snapshot().Goal
		if snapshot := m.Snapshot(); snapshot.PendingTurn == nil || *snapshot.PendingTurn != 4 {
			t.Fatalf("setup pending turn = %v, want 4", snapshot.PendingTurn)
		}
		result := m.Dispatch(GoalUpdateEvent{GoalID: ref.ID, Revision: ref.Revision, Action: "blocked", BlockedReason: "stuck"})
		if result.IsError {
			t.Fatalf("block failed: %s", replyOf(result))
		}
		if snapshot := m.Snapshot(); snapshot.PendingTurn != nil {
			t.Fatalf("blocked goal kept pending turn %d", *snapshot.PendingTurn)
		}
		end := m.Dispatch(AgentEndEvent{Usage: &GoalUsage{Tokens: 50}})
		if findAppend(end, GoalTurnType) != nil {
			t.Fatalf("blocked goal admitted a round: %+v", end.Effects)
		}
		if got := m.Snapshot().Goal.TurnsStarted; got != 3 {
			t.Fatalf("blocked goal turnsStarted = %d, want 3", got)
		}
	})
}
