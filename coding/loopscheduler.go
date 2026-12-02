package coding

// The recurring-prompt scheduler behind /loop: one prompt that fires every
// interval for as long as the session stays open. A session runs at most one
// loop, so the scheduler holds a single job slot rather than a list: nothing has
// to be told apart from anything else, and there is no id to pass back. A second
// schedule retunes that slot, so a cadence can be corrected without ending the
// loop (D573).

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LoopJob is the session's one scheduled prompt. It fires every Interval until
// the user finishes it or it reaches its maximum age; there are no one-off jobs,
// so a schedule that should not repeat is not expressible.
type LoopJob struct {
	Prompt string
	// Interval is how long after each fire the next one is due.
	Interval time.Duration
	// HumanSchedule is the label the command reports for Interval.
	HumanSchedule string
	CreatedAt     time.Time
	LastFiredAt   time.Time
	// NextFire is when the job is next due.
	NextFire time.Time
	// MaxAge ends a loop; zero means never.
	MaxAge time.Duration
	// SelfPaced is a self-paced /loop: it re-arms itself at Interval when it
	// fires, so the loop runs until the user finishes it (D568).
	SelfPaced bool
	// Finishing is a loop the user asked to finish: it fires no further run, and
	// the run already in flight is its last. The job stays armed until that run
	// settles.
	Finishing bool
}

// LoopRecurringMaxAge is how long a loop lives. The reference expires a recurring
// schedule after 30 days, so a forgotten loop does not run forever.
const LoopRecurringMaxAge = 30 * 24 * time.Hour

// LoopDefaultWakeupDelay is the shortest interval a self-paced /loop re-arms at.
// The first run is armed with delay 0 so it starts at once; re-arming at zero
// made the job due on every scheduler pass, which spun the timer and enqueued a
// prompt per pass. One minute is also the tool's own floor (D568).
const LoopDefaultWakeupDelay = time.Minute

// errLoopInterval reports an interval a loop cannot run at.
func errLoopInterval(interval time.Duration) error {
	return fmt.Errorf("invalid interval %s: use a positive interval of at least one minute", humanDuration(interval))
}

// errSchedulerStopped reports a schedule attempt on a closed session.
func errSchedulerStopped() error {
	return errors.New("the session is closed, so no prompt can be scheduled")
}

// errLoopFinishing reports a schedule attempt on a loop the user is finishing: it
// fires no further run, so there is no cadence left to retune, and reviving it
// would undo the user's finish.
func errLoopFinishing() error {
	return errors.New("the loop is finishing after its current run; start a new one once it ends")
}

// LoopScheduler owns the session's loop. A fired prompt is handed to the enqueue
// callback, which the host wires to its own submission path so a fire arrives as
// ordinary user input rather than a special event.
type LoopScheduler struct {
	mu      sync.Mutex
	job     *LoopJob
	now     func() time.Time
	enqueue func(prompt string)
	timer   *time.Timer
	started bool
	stopped bool
	// fire, when set, receives the due job instead of enqueue receiving its
	// prompt, so the host can retry one whose delivery met a busy agent (D537).
	fire func(job LoopJob)

	// nudge wakes the timer loop when the job changes.
	nudge chan struct{}
	done  chan struct{}
}

// NewLoopScheduler creates a scheduler. now defaults to time.Now and enqueue is
// required for a fire to do anything.
func NewLoopScheduler(now func() time.Time, enqueue func(prompt string)) *LoopScheduler {
	if now == nil {
		now = time.Now
	}
	return &LoopScheduler{now: now, enqueue: enqueue, nudge: make(chan struct{}, 1), done: make(chan struct{})}
}

// Start begins the timer loop. It is safe to call once; a second call is a
// no-op.
func (s *LoopScheduler) Start() {
	s.mu.Lock()
	if s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go s.run()
}

// Running reports whether the timer loop was started and is not yet stopped.
func (s *LoopScheduler) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started && !s.stopped
}

// Stop ends the timer loop and drops the loop, so a closed session leaves no
// goroutine and no pending fire.
func (s *LoopScheduler) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.job = nil
	s.mu.Unlock()
	close(s.done)
}

// minLoopInterval is the shortest a loop can repeat at: a timer that fires faster
// would spin the scheduler, and a sub-minute cadence is never what a person means
// by "every N".
const minLoopInterval = time.Minute

// Add starts a loop that repeats prompt every interval. A loop already armed is
// retuned in place rather than reported: one loop runs at a time, so the new
// interval and prompt are what that loop runs (D573). The loop is never stopped
// by this: a loop the user is finishing stays finishing.
// A non-positive or sub-minute interval is an error.
func (s *LoopScheduler) Add(interval time.Duration, prompt string, maxAge time.Duration) (LoopJob, error) {
	if interval < minLoopInterval {
		return LoopJob{}, errLoopInterval(interval)
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return LoopJob{}, errSchedulerStopped()
	}
	if s.job != nil && s.job.Finishing {
		return LoopJob{}, errLoopFinishing()
	}
	s.job = &LoopJob{
		Prompt:        prompt,
		Interval:      interval,
		HumanSchedule: "Every " + humanDuration(interval),
		CreatedAt:     now,
		NextFire:      now.Add(interval),
		MaxAge:        maxAge,
	}
	s.wake()
	return *s.job, nil
}

// SetSelfPaced starts the self-paced loop: its next run is due after delay, and
// it re-arms itself at that interval thereafter. /loop owns this entry point; like
// Add, it replaces the armed loop, because a new /loop means the new one (D573).
// It does not replace a loop the user is finishing, whose last run is in flight.
func (s *LoopScheduler) SetSelfPaced(delay time.Duration, prompt string) (LoopJob, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return LoopJob{}, errSchedulerStopped()
	}
	s.job = &LoopJob{
		Prompt:        prompt,
		HumanSchedule: wakeupSchedule(delay),
		CreatedAt:     now,
		NextFire:      now.Add(delay),
		Interval:      max(delay, LoopDefaultWakeupDelay),
		SelfPaced:     true,
	}
	s.wake()
	return *s.job, nil
}

// Now is the scheduler's clock, so the listing compares the loop's next run with
// the same time the scheduler fires by.
func (s *LoopScheduler) Now() time.Time { return s.now() }

// LoopWhenIdleSchedule is a zero-delay start's schedule: it has no clock time, so
// a listing shows no next run beside it.
const LoopWhenIdleSchedule = "Once, when the agent is idle"

// wakeupSchedule describes a self-paced start for listings. A zero delay is a
// /loop typed while the agent was busy (D537): it runs once the agent is idle,
// which "in 0 seconds" misstated.
func wakeupSchedule(delay time.Duration) string {
	if delay <= 0 {
		return LoopWhenIdleSchedule
	}
	return "Once, in " + humanDuration(delay)
}

// SetFire hands the due job to fire instead of its prompt to enqueue. The host
// uses it to skip or postpone a fire while the agent is busy (D537).
func (s *LoopScheduler) SetFire(fire func(job LoopJob)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fire = fire
}

// Postpone makes the loop due again after delay: a fire the host could not
// deliver yet (the agent was busy, D537) stays armed rather than being lost. A
// stopped scheduler is not revived.
func (s *LoopScheduler) Postpone(delay time.Duration) bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.job == nil {
		return false
	}
	s.job.NextFire = now.Add(delay)
	s.wake()
	return true
}

// Count reports whether a loop is armed, for the divider's per-render read.
func (s *LoopScheduler) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job == nil {
		return 0
	}
	return 1
}

// Job returns the loop, and false when none is armed.
func (s *LoopScheduler) Job() (LoopJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job == nil {
		return LoopJob{}, false
	}
	return *s.job, true
}

// Clear ends the loop, which is what /loop finish does once the loop has no run
// in flight, and what a session switch and a shutdown do.
func (s *LoopScheduler) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.job = nil
	s.wake()
}

// MarkRunning records that the loop has a run in flight, for one the host started
// itself: /loop submits an idle agent's first self-paced run directly, so without
// this the scheduler saw a loop that had never fired and Finish cleared it
// instead of letting that iteration finish.
func (s *LoopScheduler) MarkRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job == nil {
		return false
	}
	s.job.LastFiredAt = s.now()
	return true
}

// Finish asks the loop to stop after the run that is already going. It fires no
// further run, and the job stays armed until the host reports that run settled
// with EndRun, so the divider's count still shows a loop that is running.
//
// It reports deferred true when the job stays armed for its run to end, and ok
// false when no loop is armed or it is already finishing. A loop with no run in
// flight has no iteration to finish, so it is cleared at once and reports
// deferred false.
func (s *LoopScheduler) Finish() (deferred, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job := s.job
	if job == nil || job.Finishing {
		return false, false
	}
	if job.LastFiredAt.IsZero() {
		s.job = nil
		s.wake()
		return false, true
	}
	job.Finishing = true
	s.wake()
	return true, true
}

// EndRun clears the loop once the last run it was to fire has settled: the user
// finished it, so that run was the final one. A loop that never fired has no run
// to wait for and was already cleared by Finish.
func (s *LoopScheduler) EndRun() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.job != nil && s.job.Finishing {
		s.job = nil
		s.wake()
	}
}

// wake nudges the timer loop without blocking.
func (s *LoopScheduler) wake() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// run fires the loop as its time arrives. It waits on a timer for the next fire,
// so an idle session with no loop holds no timer at all.
func (s *LoopScheduler) run() {
	for {
		wait, ok := s.nextWait()
		if !ok {
			select {
			case <-s.done:
				return
			case <-s.nudge:
				continue
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-s.done:
			timer.Stop()
			return
		case <-s.nudge:
			timer.Stop()
			continue
		case <-timer.C:
			s.fireDue()
		}
	}
}

// FireDueForTest runs one scheduler pass. Package Tests cannot reach fireDue
// directly from another package. The timer loop calls the same function.
func (s *LoopScheduler) FireDueForTest() { s.fireDue() }

// nextWait reports how long until the loop is due.
func (s *LoopScheduler) nextWait() (time.Duration, bool) {
	// Snapshot the clock under the lock and call it after unlocking: now is a func
	// value, and calling one while holding a lock runs caller code with it held
	// (internal/lockcall, AGENTS.md).
	s.mu.Lock()
	now := s.now
	if s.job == nil || s.job.Finishing {
		s.mu.Unlock()
		return 0, false
	}
	next := s.job.NextFire
	s.mu.Unlock()
	wait := next.Sub(now())
	if wait < 0 {
		wait = 0
	}
	return wait, true
}

// fireDue delivers the loop if it is due and advances it.
func (s *LoopScheduler) fireDue() {
	// Read the clock before taking the lock: now is a func value, and calling one
	// under a held lock runs caller code with it held (internal/lockcall). The
	// pass needs the value while it holds the lock, so the read moves out instead
	// of the call; a loop that falls due in between is caught by the next pass,
	// which nextWait schedules immediately.
	now := s.now()
	s.mu.Lock()
	job := s.job
	if job == nil || job.NextFire.After(now) {
		s.mu.Unlock()
		return
	}
	job.LastFiredAt = now
	if job.Finishing {
		// The user finished this loop: its last run already happened, so it fires
		// nothing more and EndRun clears it once that run settles.
		s.mu.Unlock()
		return
	}
	fired := *job
	// Advance from whichever is later, the last fire or now. A wake-up can arrive
	// long after the loop was due (a suspended machine, or a timer that could not
	// run), and one interval past the last fire leaves the loop still due: the
	// timer would find a zero wait and spin, enqueuing a prompt per turn for every
	// interval that fell in the gap.
	from := job.NextFire
	if now.After(from) {
		from = now
	}
	next := from.Add(job.Interval)
	if job.MaxAge > 0 && next.Sub(job.CreatedAt) >= job.MaxAge {
		s.job = nil
	} else {
		job.NextFire = next
	}
	enqueue, fire := s.enqueue, s.fire
	s.mu.Unlock()
	switch {
	case fire != nil:
		fire(fired)
	case enqueue != nil:
		enqueue(fired.Prompt)
	}
}

// ParseLoopInput splits `/loop [interval] <prompt>` the way the command does: a
// leading `5m`/`2h` token, else a trailing `every 20m`/`every 5 minutes` clause,
// else no interval at all, in which case the whole input is the prompt and the
// loop self-paces. It reports the interval (zero when none) and the prompt.
//
// Examples: `5m /babysit-prs` gives 5m and `/babysit-prs`; `check the deploy
// every 20m` gives 20m and `check the deploy`; `check every PR` has no interval
// because what follows "every" is not a time expression.
func ParseLoopInput(input string) (time.Duration, string) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return 0, ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) > 0 {
		if interval, ok := parseLoopInterval(fields[0]); ok && len(fields) > 1 {
			return interval, strings.TrimSpace(trimmed[len(fields[0]):])
		}
	}
	if interval, prompt, ok := stripTrailingEvery(trimmed); ok {
		return interval, prompt
	}
	return 0, trimmed
}

// ParseLoopInterval reads a `5m`/`2h`/`1d` token.
func ParseLoopInterval(token string) (time.Duration, bool) {
	return parseLoopInterval(token)
}

// parseLoopInterval reads a `5m`/`2h`/`30s`/`1d` token.
func parseLoopInterval(token string) (time.Duration, bool) {
	if len(token) < 2 {
		return 0, false
	}
	number := token[:len(token)-1]
	unit := token[len(token)-1]
	value, ok := parsePositiveInt(number)
	if !ok {
		return 0, false
	}
	switch unit {
	case 's':
		return time.Duration(value) * time.Second, true
	case 'm':
		return time.Duration(value) * time.Minute, true
	case 'h':
		return time.Duration(value) * time.Hour, true
	case 'd':
		return time.Duration(value) * 24 * time.Hour, true
	}
	return 0, false
}

// stripTrailingEvery reads a trailing `every <N><unit>` or `every <N> <word>`.
func stripTrailingEvery(input string) (time.Duration, string, bool) {
	fields := strings.Fields(input)
	if len(fields) < 2 {
		return 0, "", false
	}
	// The clause is the last one or two tokens, found by scanning backwards for
	// the literal `every`.
	for index := len(fields) - 1; index >= 0; index-- {
		if fields[index] != "every" || index == len(fields)-1 {
			continue
		}
		rest := fields[index+1:]
		if len(rest) > 2 {
			continue
		}
		interval, ok := parseEveryClause(rest)
		if !ok {
			continue
		}
		prompt := strings.TrimSpace(strings.Join(fields[:index], " "))
		if prompt == "" {
			return 0, "", false
		}
		return interval, prompt, true
	}
	return 0, "", false
}

// parseEveryClause reads `<N><unit>` or `<N> <unit>`.
func parseEveryClause(fields []string) (time.Duration, bool) {
	if len(fields) == 1 {
		return parseLoopInterval(fields[0])
	}
	value, ok := parsePositiveInt(fields[0])
	if !ok {
		return 0, false
	}
	// The unit word may be plural: "5 minutes", "2 hours".
	unit := fields[1]
	if trimmed, found := strings.CutSuffix(unit, "s"); found && trimmed != "" {
		unit = trimmed
	}
	switch unit {
	case "second":
		return time.Duration(value) * time.Second, true
	case "minute":
		return time.Duration(value) * time.Minute, true
	case "hour":
		return time.Duration(value) * time.Hour, true
	case "day":
		return time.Duration(value) * 24 * time.Hour, true
	}
	return 0, false
}

// parsePositiveInt reads a decimal integer above zero.
func parsePositiveInt(text string) (int, bool) {
	value, err := strconv.Atoi(text)
	if err != nil || value <= 0 {
		return 0, false
	}
	return value, true
}
