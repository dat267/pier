package coding

// The recurring-prompt scheduler behind /loop: jobs that fire a prompt every
// interval for as long as the session stays open.

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LoopJob is one scheduled prompt. It fires every Interval until it is cancelled
// or reaches its maximum age; there are no one-off jobs, so a schedule that
// should not repeat is not expressible.
type LoopJob struct {
	ID     string
	Prompt string
	// Interval is how long after each fire the next one is due.
	Interval time.Duration
	// HumanSchedule is the label the tools report for Interval.
	HumanSchedule string
	CreatedAt     time.Time
	LastFiredAt   time.Time
	// NextFire is when this job is next due.
	NextFire time.Time
	// MaxAge ends a recurring job; zero means never.
	MaxAge time.Duration
	// SelfPaced is a self-paced /loop: it re-arms itself at Interval when it
	// fires, so the loop runs until the user finishes it (D568).
	SelfPaced bool
	// Finishing is a loop the user asked to finish: it fires no further run, and
	// the run already in flight is its last. The job stays listed until that run
	// settles.
	Finishing bool
}

// LoopRecurringMaxAge is how long a recurring job lives. The reference expires a
// recurring schedule after 30 days, so a forgotten loop does not run forever.
const LoopRecurringMaxAge = 30 * 24 * time.Hour

// LoopDefaultWakeupDelay is the shortest interval a self-paced /loop re-arms at.
// The first run is armed with delay 0 so it starts at once; re-arming at zero
// made the job due on every scheduler pass, which spun the timer and enqueued a
// prompt per pass. One minute is also the tool's own floor (D568).
const LoopDefaultWakeupDelay = time.Minute

// loopMaxJobs is the cap on concurrent jobs. A runaway loop is worse than a
// refused one, so a new schedule past the cap is an error the tool reports.
const loopMaxJobs = 50

// errLoopInterval reports an interval a schedule cannot run at.
func errLoopInterval(interval time.Duration) error {
	return fmt.Errorf("invalid interval %s: use a positive interval of at least one minute", humanDuration(interval))
}

// errLoopCapReached reports the job cap.
func errLoopCapReached(limit int) error {
	return fmt.Errorf("too many scheduled jobs (max %d); cancel one first", limit)
}

// errSchedulerStopped reports a schedule attempt on a closed session.
func errSchedulerStopped() error {
	return errors.New("the session is closed, so no prompt can be scheduled")
}

// LoopScheduler owns the session's scheduled prompts. A fired prompt is handed
// to the enqueue callback, which the host wires to its own submission path so a
// fire arrives as ordinary user input rather than a special event.
type LoopScheduler struct {
	mu      sync.Mutex
	jobs    []*LoopJob
	nextID  int
	now     func() time.Time
	enqueue func(prompt string)
	timer   *time.Timer
	started bool
	stopped bool
	// wakeupID names the self-paced loop's pending wakeup, "" when none.
	wakeupID string
	// pendingRemoval holds the ids of finishing jobs whose run is still in
	// flight, removed when the host reports that run settled.
	pendingRemoval map[string]bool
	// fire, when set, receives each due job instead of enqueue receiving its
	// prompt, so the host can retry one whose delivery met a busy agent (D537).
	fire func(job LoopJob)

	// scheduleNudge wakes the timer loop when the job set changes.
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

// Stop ends the timer loop and drops every job, so a closed session leaves no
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
	s.jobs = nil
	s.mu.Unlock()
	close(s.done)
}

// minLoopInterval is the shortest a scheduled prompt can repeat at: a timer that
// fires faster would spin the scheduler, and a sub-minute cadence is never what
// a person means by "every N".
const minLoopInterval = time.Minute

// Add schedules a prompt every interval. A non-positive or sub-minute interval
// is an error, as is a job past the cap.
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
	if len(s.jobs) >= loopMaxJobs {
		return LoopJob{}, errLoopCapReached(loopMaxJobs)
	}
	s.nextID++
	job := &LoopJob{
		ID:            loopJobID(s.nextID),
		Prompt:        prompt,
		Interval:      interval,
		HumanSchedule: "Every " + humanDuration(interval),
		CreatedAt:     now,
		NextFire:      now.Add(interval),
		MaxAge:        maxAge,
	}
	s.jobs = append(s.jobs, job)
	s.wake()
	return *job, nil
}

// SetWakeup arms the self-paced loop's next run: a one-shot job that fires
// prompt after delay. At most one wakeup is pending, so a new one replaces it.
func (s *LoopScheduler) SetWakeup(delay time.Duration, prompt string) (LoopJob, error) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return LoopJob{}, errSchedulerStopped()
	}
	s.removeLocked(s.wakeupID)
	if len(s.jobs) >= loopMaxJobs {
		return LoopJob{}, errLoopCapReached(loopMaxJobs)
	}
	s.nextID++
	job := &LoopJob{
		ID:            loopJobID(s.nextID),
		Prompt:        prompt,
		HumanSchedule: wakeupSchedule(delay),
		CreatedAt:     now,
		NextFire:      now.Add(delay),
		Interval:      delay,
		SelfPaced:     true,
	}
	s.jobs = append(s.jobs, job)
	s.wakeupID = job.ID
	s.wake()
	return *job, nil
}

// removeLocked drops the job named id, reporting whether it existed.
func (s *LoopScheduler) removeLocked(id string) bool {
	if id == "" {
		return false
	}
	for index, job := range s.jobs {
		if job.ID == id {
			s.jobs = slices.Delete(s.jobs, index, index+1)
			return true
		}
	}
	return false
}

// Remove cancels a job by id and reports whether it existed. Removing the
// self-paced loop forgets its wakeup id, so the next run does not try to clear a
// job that is already gone.
func (s *LoopScheduler) Remove(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.removeLocked(id) {
		return false
	}
	if id == s.wakeupID {
		s.wakeupID = ""
	}
	s.wake()
	return true
}

// Now is the scheduler's clock, so a listing compares a job's next run with the
// same time the scheduler fires by.
func (s *LoopScheduler) Now() time.Time { return s.now() }

// LoopWhenIdleSchedule is a zero-delay wakeup's schedule: it has no clock time,
// so a listing shows no next run beside it.
const LoopWhenIdleSchedule = "Once, when the agent is idle"

// wakeupSchedule describes a wakeup for listings. A zero delay is a /loop
// typed while the agent was busy (D537): it runs once the agent is idle, which
// "in 0 seconds" misstated.
func wakeupSchedule(delay time.Duration) string {
	if delay <= 0 {
		return LoopWhenIdleSchedule
	}
	return "Once, in " + humanDuration(delay)
}

// SetFire hands each due job to fire instead of its prompt to enqueue. The
// host uses it to skip or postpone a fire while the agent is busy (D537).
func (s *LoopScheduler) SetFire(fire func(job LoopJob)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fire = fire
}

// Postpone puts a fired job back, due again after delay, under its own id: a fire
// the host could not deliver yet (the agent was busy, D537) stays scheduled and
// listed. The job is still armed after its fire, so it is pushed back in place;
// one the loop already stopped, or a stopped scheduler, is not revived.
func (s *LoopScheduler) Postpone(job LoopJob, delay time.Duration) bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || len(s.jobs) >= loopMaxJobs {
		return false
	}
	for _, existing := range s.jobs {
		if existing.ID == job.ID {
			// Every job stays armed after its fire, so a busy delivery retries the
			// one already there rather than adding a second copy.
			existing.NextFire = now.Add(delay)
			s.wake()
			return true
		}
	}
	job.NextFire = now.Add(delay)
	s.jobs = append(s.jobs, &job)
	s.wake()
	return true
}

// Count reports how many jobs are scheduled, without copying them, for the
// footer's per-render read.
func (s *LoopScheduler) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.jobs)
}

// Jobs lists the scheduled jobs in creation order.
func (s *LoopScheduler) Jobs() []LoopJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]LoopJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		out = append(out, *job)
	}
	return out
}

// RemoveAll cancels every job, which is what a loop's stop request does.
func (s *LoopScheduler) RemoveAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = nil
	s.wakeupID = ""
	s.wake()
}

// MarkRunning records that the job named id has a run in flight, for one the host
// started itself: /loop submits an idle agent's first self-paced run directly, so
// without this the scheduler saw a job that had never fired and Finish removed it
// instead of letting that iteration finish.
func (s *LoopScheduler) MarkRunning(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, job := range s.jobs {
		if job.ID == id {
			job.LastFiredAt = s.now()
			return true
		}
	}
	return false
}

// Finish marks the job named id as finishing: it fires no further run, and the
// run already in flight is its last. The job stays scheduled and listed until the
// host reports that run settled with EndRun, which then removes it, so the
// count on the divider still shows a loop that is running.
//
// It reports deferred true when the job stays scheduled for its run to end, and
// ok false when id names no job or one already finishing. A job with no run in
// flight is removed at once, since there is no iteration left to finish, and
// reports deferred false.
func (s *LoopScheduler) Finish(id string) (deferred, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var job *LoopJob
	for _, existing := range s.jobs {
		if existing.ID == id {
			job = existing
			break
		}
	}
	if job == nil || job.Finishing {
		return false, false
	}
	if job.running() {
		job.Finishing = true
		if s.pendingRemoval == nil {
			s.pendingRemoval = map[string]bool{}
		}
		s.pendingRemoval[id] = true
		s.wake()
		return true, true
	}
	s.removeLocked(id)
	if id == s.wakeupID {
		s.wakeupID = ""
	}
	s.wake()
	return false, true
}

// EndRun drops the jobs that were finishing once their run has settled, since
// that run was their last. A job that never fired has no run to wait for and was
// already removed by Finish.
func (s *LoopScheduler) EndRun() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.pendingRemoval {
		s.removeLocked(id)
	}
	s.pendingRemoval = nil
	s.wake()
}

// running reports whether the job's run is in flight: it fired, and the next
// fire is still ahead.
func (job *LoopJob) running() bool { return !job.LastFiredAt.IsZero() }

// wake nudges the timer loop without blocking.
func (s *LoopScheduler) wake() {
	select {
	case s.nudge <- struct{}{}:
	default:
	}
}

// run fires jobs as their time arrives. It waits on a timer for the earliest
// job, so an idle session with no jobs holds no timer at all.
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

// fireDueForTest runs one scheduler pass. Package Tests cannot reach fireDue
// directly from another package. The timer loop calls the same function.
func (s *LoopScheduler) FireDueForTest() { s.fireDue() }

// nextWait reports how long until the earliest job is due.
func (s *LoopScheduler) nextWait() (time.Duration, bool) {
	// Snapshot the clock under the lock and call it after unlocking: now is a func
	// value, and calling one while holding a lock runs caller code with it held
	// (internal/lockcall, AGENTS.md).
	s.mu.Lock()
	now := s.now
	if len(s.jobs) == 0 {
		s.mu.Unlock()
		return 0, false
	}
	var earliest time.Time
	for _, job := range s.jobs {
		if earliest.IsZero() || job.NextFire.Before(earliest) {
			earliest = job.NextFire
		}
	}
	if earliest.IsZero() {
		s.mu.Unlock()
		return 0, false
	}
	s.mu.Unlock()
	wait := earliest.Sub(now())
	if wait < 0 {
		wait = 0
	}
	return wait, true
}

// fireDue enqueues every job that is due and advances or deletes each of them.
func (s *LoopScheduler) fireDue() {
	// Read the clock before taking the lock: now is a func value, and calling one
	// under a held lock runs caller code with it held (internal/lockcall). The
	// walk needs the value while it holds the lock, so the read moves out instead
	// of the call; a job that falls due in between is caught by the next pass,
	// which nextWait schedules immediately.
	now := s.now()
	s.mu.Lock()
	var due []LoopJob
	kept := s.jobs[:0]
	for _, job := range s.jobs {
		if job.NextFire.After(now) {
			kept = append(kept, job)
			continue
		}
		job.LastFiredAt = now
		if job.Finishing {
			// The user finished this loop: its last run already happened, so it
			// fires nothing more and EndRun removes it once that run settles.
			continue
		}
		due = append(due, *job)
		// A self-paced /loop re-arms itself at its own interval: the loop must not
		// depend on the run remembering to schedule the next one, which is what
		// silently ended the loop whenever a run finished without that call
		// (D568). stop clears the job instead.
		if job.SelfPaced {
			job.NextFire = now.Add(max(job.Interval, LoopDefaultWakeupDelay))
			kept = append(kept, job)
			continue
		}
		// A job advances by its interval and ends once the next run falls past
		// its maximum age.
		// Advance from whichever is later, the last fire or now. A wake-up can
		// arrive long after the job was due (a suspended machine, or a timer that
		// could not run), and one interval past the last fire leaves the job still
		// due: the timer would find nextWait 0 and spin, enqueuing a prompt per
		// turn for every interval that fell in the gap.
		from := job.NextFire
		if now.After(from) {
			from = now
		}
		next := from.Add(job.Interval)
		if job.MaxAge > 0 && next.Sub(job.CreatedAt) >= job.MaxAge {
			continue
		}
		job.NextFire = next
		kept = append(kept, job)
	}
	s.jobs = kept
	enqueue, fire := s.enqueue, s.fire
	s.mu.Unlock()
	for _, job := range due {
		switch {
		case fire != nil:
			fire(job)
		case enqueue != nil:
			enqueue(job.Prompt)
		}
	}
}

// loopJobID builds a short job id.
func loopJobID(sequence int) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	if sequence <= 0 {
		return "0"
	}
	var digits []byte
	for sequence > 0 {
		digits = append(digits, alphabet[sequence%len(alphabet)])
		sequence /= len(alphabet)
	}
	slices.Reverse(digits)
	return string(digits)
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
