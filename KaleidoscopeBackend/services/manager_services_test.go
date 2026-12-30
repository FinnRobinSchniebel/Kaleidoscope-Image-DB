package services

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/imageset"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// published records the reports scheduler tests publish, per user.
var published = struct {
	mu     sync.Mutex
	byUser map[string]int
	last   map[string]*notification.ImportReport
	hooks  map[string]func() error //runs while the user's report is published; its error fails that
}{byUser: make(map[string]int), last: make(map[string]*notification.ImportReport), hooks: make(map[string]func() error)}

// TestMain swaps publishReport for a recorder before any test starts a
// scheduler, so no test writes to the database. It first computes plain
// white's hash, as main does at startup.
func TestMain(m *testing.M) {

	if err := imageset.ComputePlainPageHash(); err != nil {
		log.Fatal(err)
	}

	publishReport = func(userID string, payload notification.Payload) error {

		published.mu.Lock()
		published.byUser[userID]++
		published.last[userID] = payload.(*notification.ImportReport)
		hook := published.hooks[userID]
		published.mu.Unlock()
		if hook != nil {
			return hook()
		}
		return nil
	}
	os.Exit(m.Run())
}

func countPublished(userID string) int {
	published.mu.Lock()
	defer published.mu.Unlock()
	return published.byUser[userID]
}

// lastPublished returns the user's last published report, nil if there's none.
func lastPublished(userID string) *notification.ImportReport {
	published.mu.Lock()
	defer published.mu.Unlock()
	return published.last[userID]
}

// hookPublish runs hook while a report of user's is being published.
func hookPublish(userID string, hook func() error) {
	published.mu.Lock()
	defer published.mu.Unlock()
	published.hooks[userID] = hook
}

// resetPublished forgets the users' reports and hooks.
func resetPublished(users ...string) {

	published.mu.Lock()
	defer published.mu.Unlock()
	for _, user := range users {
		delete(published.byUser, user)
		delete(published.last, user)
		delete(published.hooks, user)
	}
}

// eventLog records what test tasks did, in order.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(event string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
}

func (l *eventLog) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

// newTestScheduler returns an unstarted scheduler with service "svc" and the
// given users, whose published counts start at 0, and a stop that is safe to call
// more than once; it also runs when the test ends.
func newTestScheduler(t *testing.T, cfg ServiceConfig, users ...string) (*Scheduler, func()) {
	t.Helper()

	resetPublished(users...)
	s := NewScheduler()
	s.RegisterService("svc", cfg)
	for _, user := range users {
		if err := s.AddUser("svc", user); err != nil {
			t.Fatal(err)
		}
	}

	var once sync.Once
	stop := func() { once.Do(s.Stop) }
	t.Cleanup(stop)
	return s, stop
}

// userContext returns the context user's tasks on "svc" run under.
func userContext(t *testing.T, s *Scheduler, user string) context.Context {

	t.Helper()
	entry, err := s.findUser("svc", user)
	if err != nil {
		t.Fatal(err)
	}
	return entry.ctx
}

func enqueueTest(t *testing.T, s *Scheduler, user string, task Task) {
	t.Helper()
	if err := s.Enqueue(userContext(t, s, user), "svc", user, task); err != nil {
		t.Fatal(err)
	}
}

// startTestSync makes a sync of user's on "svc" active, as runSync does, without
// a database. endCall ends its Sync call with err.
func startTestSync(t *testing.T, s *Scheduler, user string) (progress *syncProgress, endCall func(err error)) {

	t.Helper()
	ctx := userContext(t, s, user)
	progress = newSyncProgress("svc")
	if _, running := s.activeSyncs.LoadOrStore(syncKey("svc", user), progress); running {
		t.Fatalf("user %s already has an active sync", user)
	}

	return progress, func(err error) {
		if progress.finishTask(ctx, nil, err) {
			s.completeSync("svc", user, progress)
		}
	}
}

// waitForSyncEnd waits until user's sync on "svc" is released and returns its report.
func waitForSyncEnd(t *testing.T, s *Scheduler, user string) *notification.ImportReport {

	t.Helper()
	waitUntil(t, func() bool { return !s.IsSyncing("svc", user) }, "the sync of "+user+" to end")
	report := lastPublished(user)
	if n := countPublished(user); n != 1 || report == nil {
		t.Fatalf("%s: report published %d times, want once", user, n)
	}
	return report
}

// waitUntil polls condition, failing the test after 5 seconds.
func waitUntil(t *testing.T, condition func() bool, what string) {

	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !condition(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// addedTask returns a task that reports ref as added.
func addedTask(ref string) Task {
	return func(context.Context) ([]notification.ItemResult, error) {
		return []notification.ItemResult{{Kind: notification.ItemAdded, Ref: ref}}, nil
	}
}

func waitFor(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestEnqueueAttachesActiveSync(t *testing.T) {
	s := NewScheduler()
	s.RegisterService("svc", ServiceConfig{})
	if err := s.AddUser("svc", "u"); err != nil {
		t.Fatal(err)
	}
	ctx := userContext(t, s, "u")
	noop := func(context.Context) ([]notification.ItemResult, error) { return nil, nil }

	first := newSyncProgress("svc")
	s.activeSyncs.Store(syncKey("svc", "u"), first)
	if err := s.Enqueue(ctx, "svc", "u", noop); err != nil {
		t.Fatal(err)
	}
	second := newSyncProgress("svc")
	s.activeSyncs.Store(syncKey("svc", "u"), second)
	if err := s.Enqueue(ctx, "svc", "u", noop); err != nil {
		t.Fatal(err)
	}

	ss, _ := s.service("svc")
	for i, want := range []*syncProgress{first, second} {
		next, _, ok := ss.nextTask()
		if !ok || next.progress != want {
			t.Errorf("task %d attached to %p, want %p", i, next.progress, want)
		}
	}
}

func TestPausedTaskLetsOtherUsersRun(t *testing.T) {

	//2 per turn, so a run loop that kept A's turn after the pause would resume A before B
	s, _ := newTestScheduler(t, ServiceConfig{QueriesPerTurn: 2}, "turn-a", "turn-b")
	var log eventLog
	finished := make(chan struct{})

	enqueueTest(t, s, "turn-a", func(ctx context.Context) ([]notification.ItemResult, error) {
		log.add("A starts")
		if err := imageset.Pause(ctx); err != nil {
			t.Errorf("pause: %v", err)
		}
		log.add("A ends")
		close(finished)
		return nil, nil
	})
	enqueueTest(t, s, "turn-b", func(context.Context) ([]notification.ItemResult, error) {
		log.add("B")
		return nil, nil
	})

	s.Start()
	waitFor(t, finished, "A to finish")

	if got, want := log.list(), []string{"A starts", "B", "A ends"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v: B must run while A is paused", got, want)
	}
}

func TestPausedTaskKeepsUserOrder(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "order-a")
	var log eventLog
	finished := make(chan struct{})

	enqueueTest(t, s, "order-a", func(ctx context.Context) ([]notification.ItemResult, error) {
		for range 2 {
			if err := imageset.Pause(ctx); err != nil {
				t.Errorf("pause: %v", err)
			}
		}
		log.add("task 1 ends")
		return nil, nil
	})
	enqueueTest(t, s, "order-a", func(context.Context) ([]notification.ItemResult, error) {
		log.add("task 2 starts")
		close(finished)
		return nil, nil
	})

	s.Start()
	waitFor(t, finished, "task 2")

	if got, want := log.list(), []string{"task 1 ends", "task 2 starts"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v: a paused task resumes before the user's next task", got, want)
	}
}

func TestPauseGivesUpAfterLimit(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "limit-a")
	finished := make(chan struct{})
	var pauses int
	var gaveUp, again error
	var againTook time.Duration

	enqueueTest(t, s, "limit-a", func(ctx context.Context) ([]notification.ItemResult, error) {
		defer close(finished)
		for {
			if gaveUp = imageset.Pause(ctx); gaveUp != nil {
				break
			}
			pauses++
		}

		start := time.Now()
		again = imageset.Pause(ctx)
		againTook = time.Since(start)
		return nil, nil
	})

	s.Start()
	waitFor(t, finished, "the task to give up")

	if pauses != maxTaskPauses || !errors.Is(gaveUp, errTaskGaveUp) {
		t.Errorf("%d pauses then %v; want %d, then errTaskGaveUp", pauses, gaveUp, maxTaskPauses)
	}

	if !errors.Is(again, errTaskGaveUp) || againTook > 100*time.Millisecond {
		t.Errorf("pausing after giving up: %v after %v; want errTaskGaveUp at once", again, againTook)
	}
}

func TestResumeWaitsForDelay(t *testing.T) {

	const delay = 30 * time.Millisecond
	s, _ := newTestScheduler(t, ServiceConfig{Delay: delay}, "delay-a")
	finished := make(chan struct{})
	var paused time.Duration

	enqueueTest(t, s, "delay-a", func(ctx context.Context) ([]notification.ItemResult, error) {
		defer close(finished)
		start := time.Now()
		if err := imageset.Pause(ctx); err != nil {
			t.Errorf("pause: %v", err)
		}
		paused = time.Since(start)
		return nil, nil
	})

	s.Start()
	waitFor(t, finished, "the resume")

	if paused < delay {
		t.Errorf("resumed after %v, want at least the %v Delay", paused, delay)
	}
}

// pauseBesideBlockedTask enqueues a task for user that pauses once, then a task
// for other that blocks until release closes, so the run loop is busy while user's
// task stays paused. It starts s and returns once both have happened; pauseErr
// receives the pause's result.
func pauseBesideBlockedTask(t *testing.T, s *Scheduler, user, other string, release <-chan struct{}) (pauseErr <-chan error, taskDone <-chan struct{}) {
	t.Helper()

	errs := make(chan error, 2)
	done := make(chan struct{})
	enqueueTest(t, s, user, func(ctx context.Context) ([]notification.ItemResult, error) {
		defer close(done)
		errs <- imageset.Pause(ctx)

		//once cancelled, a task never pauses again
		start := time.Now()
		if err := imageset.Pause(ctx); err == nil || time.Since(start) > 100*time.Millisecond {
			t.Errorf("pausing after cancellation: %v after %v; want an error at once", err, time.Since(start))
		}
		return nil, nil
	})

	blocked := make(chan struct{})
	enqueueTest(t, s, other, func(context.Context) ([]notification.ItemResult, error) {
		close(blocked)
		<-release
		return nil, nil
	})

	s.Start()
	waitFor(t, blocked, "the other user's task")
	return errs, done
}

func TestSyncEndsAfterItsLastTask(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "last-a", "last-b")
	stillRunning := func(when string) {
		if !s.IsSyncing("svc", "last-a") || countPublished("last-a") != 0 {
			t.Errorf("%s: active %t, %d reports; want the sync still running", when, s.IsSyncing("svc", "last-a"), countPublished("last-a"))
		}
	}

	_, endCall := startTestSync(t, s, "last-a")
	enqueueTest(t, s, "last-a", func(ctx context.Context) ([]notification.ItemResult, error) {

		stillRunning("while its last task runs")
		if err := imageset.Pause(ctx); err != nil {
			t.Errorf("pause: %v", err)
		}
		stillRunning("after its last task resumed")
		return []notification.ItemResult{{Kind: notification.ItemAdded, Ref: "1"}}, nil
	})

	//one task at a time, so B runs while A's task is paused
	enqueueTest(t, s, "last-b", func(context.Context) ([]notification.ItemResult, error) {
		stillRunning("while its last task is paused")
		return nil, nil
	})
	endCall(nil)
	stillRunning("after its Sync call, with a task queued")

	s.Start()
	report := waitForSyncEnd(t, s, "last-a")
	if report.Outcome != notification.OutcomeCompleted || report.Error != "" || len(report.Added) != 1 || report.Finished.IsZero() {
		t.Errorf("report = %+v, want it completed with no error and the task's item", report)
	}
}

func TestFollowUpTaskKeepsSyncRunning(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "follow-a")
	_, endCall := startTestSync(t, s, "follow-a")
	enqueueTest(t, s, "follow-a", func(ctx context.Context) ([]notification.ItemResult, error) {
		return nil, s.Enqueue(ctx, "svc", "follow-a", func(context.Context) ([]notification.ItemResult, error) {

			if !s.IsSyncing("svc", "follow-a") || countPublished("follow-a") != 0 {
				t.Error("the sync ended before its follow-up ran")
			}
			return []notification.ItemResult{{Kind: notification.ItemAdded, Ref: "1"}}, nil
		})
	})
	endCall(nil)

	s.Start()
	if report := waitForSyncEnd(t, s, "follow-a"); report.Outcome != notification.OutcomeCompleted || len(report.Added) != 1 {
		t.Errorf("report = %+v, want it completed with the follow-up's item", report)
	}
}

func TestFailedTasksFailTheSync(t *testing.T) {

	panics := func(context.Context) ([]notification.ItemResult, error) { panic("a bug in a task") }
	failsToList := func(context.Context) ([]notification.ItemResult, error) {
		return []notification.ItemResult{{Kind: notification.ItemAdded, Ref: "listed"}}, fmt.Errorf("%w: page 2", notification.ErrServiceRequest)
	}

	for _, test := range []struct {
		user   string
		tasks  []Task
		reason string
		added  int
		failed int
	}{
		{"panic-alone", []Task{panics}, "server error", 0, 1},
		{"panic-first", []Task{panics, addedTask("1"), addedTask("2")}, "server error", 2, 1},
		{"error-first", []Task{failsToList, addedTask("1")}, notification.ErrServiceRequest.Error(), 2, 0},
		{"panic-then-error", []Task{panics, failsToList}, notification.ErrServiceRequest.Error(), 1, 1},
	} {

		s, stop := newTestScheduler(t, ServiceConfig{}, test.user)
		_, endCall := startTestSync(t, s, test.user)
		for _, task := range test.tasks {
			enqueueTest(t, s, test.user, task)
		}
		endCall(nil)

		s.Start()
		report := waitForSyncEnd(t, s, test.user)
		stop()
		if report.Outcome != notification.OutcomeFailed || report.Error != test.reason {
			t.Errorf("%s: %s with %q, want failed with %q", test.user, report.Outcome, report.Error, test.reason)
		}

		if len(report.Added) != test.added || len(report.Failed) != test.failed {
			t.Errorf("%s: %d added and %d failed items, want %d and %d", test.user, len(report.Added), len(report.Failed), test.added, test.failed)
		}

		if test.failed == 1 && len(report.Failed) == 1 && report.Failed[0].Reason != "server error" {
			t.Errorf("%s: the panic's item says %q, want \"server error\"", test.user, report.Failed[0].Reason)
		}
	}
}

func TestSyncIsReleasedAfterPublishing(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "publish-a", "publish-b", "publish-c")
	for user, publishErr := range map[string]error{"publish-a": nil, "publish-b": errors.New("the database is gone")} {

		hookPublish(user, func() error {
			if !s.IsSyncing("svc", user) {
				t.Errorf("%s: released before its report was stored", user)
			}
			return publishErr
		})

		_, endCall := startTestSync(t, s, user)
		endCall(nil)
		if s.IsSyncing("svc", user) || countPublished(user) != 1 {
			t.Errorf("%s: active %t, published %d times; want it released after one try", user, s.IsSyncing("svc", user), countPublished(user))
		}
	}

	//a disconnect can free the guard during the publish, and a newer sync take it
	newer := newSyncProgress("svc")
	hookPublish("publish-c", func() error {
		s.activeSyncs.Store(syncKey("svc", "publish-c"), newer)
		return nil
	})

	_, endCall := startTestSync(t, s, "publish-c")
	endCall(nil)
	if active, ok := s.activeSyncs.Load(syncKey("svc", "publish-c")); !ok || active != newer {
		t.Error("an ended sync released the newer sync's guard")
	}
}

// expectCancelled checks that user's one published report is a cancelled one
// with want added items.
func expectCancelled(t *testing.T, user string, want int) {

	t.Helper()
	report := lastPublished(user)
	if n := countPublished(user); n != 1 || report == nil {
		t.Fatalf("%s: report published %d times, want once", user, n)
	}

	if report.Outcome != notification.OutcomeCancelled || report.Error != notification.ErrSyncCancelled.Error() || len(report.Added) != want {
		t.Errorf("%s: %s with %q and %d added items, want cancelled with %q and %d", user, report.Outcome, report.Error, len(report.Added), notification.ErrSyncCancelled.Error(), want)
	}
}

func TestRemoveUserWakesPausedTask(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "remove-a", "remove-b")
	_, endCall := startTestSync(t, s, "remove-a")
	release := make(chan struct{})
	defer close(release)
	pauseErr, taskDone := pauseBesideBlockedTask(t, s, "remove-a", "remove-b", release)
	enqueueTest(t, s, "remove-a", addedTask("never runs"))
	endCall(nil)
	if countPublished("remove-a") != 0 {
		t.Fatal("the report was published while its task was paused")
	}

	if err := s.RemoveUser("svc", "remove-a"); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-pauseErr:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("pause returned %v, want a cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the paused task was never woken")
	}
	waitFor(t, taskDone, "the woken task to return")
	expectCancelled(t, "remove-a", 0)
}

func TestRemoveUserCancelsRunningSync(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "running-a")
	_, endCall := startTestSync(t, s, "running-a")
	running, release := make(chan struct{}), make(chan struct{})

	//an error from before the disconnect doesn't make it a failed sync
	enqueueTest(t, s, "running-a", func(context.Context) ([]notification.ItemResult, error) {
		return nil, notification.ErrServiceRequest
	})
	enqueueTest(t, s, "running-a", func(context.Context) ([]notification.ItemResult, error) {
		close(running)
		<-release
		return []notification.ItemResult{{Kind: notification.ItemAdded, Ref: "1"}}, nil
	})
	enqueueTest(t, s, "running-a", addedTask("never runs"))
	endCall(nil)

	s.Start()
	waitFor(t, running, "the second task")
	if err := s.RemoveUser("svc", "running-a"); err != nil {
		t.Fatal(err)
	}

	if countPublished("running-a") != 0 {
		t.Error("the report was published while a task was still running")
	}

	close(release)
	waitForSyncEnd(t, s, "running-a")
	expectCancelled(t, "running-a", 1)
}

func TestOldTaskCannotQueueIntoNewSync(t *testing.T) {

	const user = "outlive-a"
	s, _ := newTestScheduler(t, ServiceConfig{}, user)
	_, endOldCall := startTestSync(t, s, user)
	running, release := make(chan struct{}), make(chan struct{})
	queueErr := make(chan error, 1)
	enqueueTest(t, s, user, func(ctx context.Context) ([]notification.ItemResult, error) {

		close(running)
		<-release
		err := s.Enqueue(ctx, "svc", user, addedTask("from the old sync"))
		queueErr <- err
		return nil, err
	})
	endOldCall(nil)

	s.Start()
	waitFor(t, running, "the old task")

	//a disconnect, a reconnect and a new sync, all while the old task runs
	if err := s.RemoveUser("svc", user); err != nil {
		t.Fatal(err)
	}
	s.clearActiveSync("svc", user)
	if err := s.AddUser("svc", user); err != nil {
		t.Fatal(err)
	}
	fresh, endFreshCall := startTestSync(t, s, user)

	close(release)
	if err := <-queueErr; !errors.Is(err, context.Canceled) || !errors.Is(err, notification.ErrSyncStopped) {
		t.Errorf("the old task's Enqueue returned %v, want it stopped by a cancellation", err)
	}
	waitUntil(t, func() bool { return countPublished(user) == 1 }, "the old sync's report")
	expectCancelled(t, user, 0)

	fresh.mu.Lock()
	unfinished := fresh.unfinished
	fresh.mu.Unlock()
	if active, _ := s.activeSyncs.Load(syncKey("svc", user)); active != fresh || unfinished != 1 {
		t.Errorf("the new sync is active %t with %d unfinished, want it untouched with its Sync call", active == fresh, unfinished)
	}

	endFreshCall(nil)
	if report := lastPublished(user); countPublished(user) != 2 || report.Outcome != notification.OutcomeCompleted || len(report.Added) != 0 {
		t.Errorf("the new sync: %d reports, last %+v; want it completed without the old task's work", countPublished(user), report)
	}
}

func TestSyncCountUnderDisconnects(t *testing.T) {

	const users, depth = 60, 3
	names := make([]string, users)
	for i := range names {
		names[i] = fmt.Sprintf("load-%d", i)
	}
	s, _ := newTestScheduler(t, ServiceConfig{}, names...)

	//each task queues two more until depth, 15 in all
	var branch func(user string, level int) Task
	branch = func(user string, level int) Task {
		return func(ctx context.Context) ([]notification.ItemResult, error) {

			var err error
			for range 2 {
				if level < depth {
					err = errors.Join(err, s.Enqueue(ctx, "svc", user, branch(user, level+1)))
				}
			}
			return []notification.ItemResult{{Kind: notification.ItemAdded, Ref: user}}, err
		}
	}

	s.Start()
	syncs := make([]*syncProgress, users)
	var work sync.WaitGroup
	for i, user := range names {

		progress, endCall := startTestSync(t, s, user)
		syncs[i] = progress
		ctx := userContext(t, s, user)
		work.Go(func() { endCall(s.Enqueue(ctx, "svc", user, branch(user, 0))) })
		if i%2 == 1 {
			work.Go(func() {
				time.Sleep(time.Duration(i%7) * 100 * time.Microsecond)
				if err := s.RemoveUser("svc", user); err != nil {
					t.Error(err)
				}
			})
		}
	}
	work.Wait()

	for i, user := range names {

		report := waitForSyncEnd(t, s, user)
		syncs[i].mu.Lock()
		unfinished := syncs[i].unfinished
		syncs[i].mu.Unlock()
		if unfinished != 0 {
			t.Errorf("%s: %d unfinished after the sync ended", user, unfinished)
		}

		if i%2 == 0 && (report.Outcome != notification.OutcomeCompleted || len(report.Added) != 15) {
			t.Errorf("%s: %s with %d items, want completed with 15", user, report.Outcome, len(report.Added))
		}

		if i%2 == 1 && report.Outcome == notification.OutcomeFailed {
			t.Errorf("%s: failed with %q, want a disconnect never to read as a failure", user, report.Error)
		}
	}
}

func TestRemovedUserIsAlreadyCancelled(t *testing.T) {

	const rounds = 3000
	s, _ := newTestScheduler(t, ServiceConfig{})
	for range rounds {

		if err := s.AddUser("svc", "gone-a"); err != nil {
			t.Fatal(err)
		}

		ctx := userContext(t, s, "gone-a")
		var watchers sync.WaitGroup
		for range 3 {
			watchers.Go(func() {
				for s.IsUserRegistered("svc", "gone-a") {
				}
				if ctx.Err() == nil {
					t.Error("the user was gone before their context was cancelled")
				}
			})
		}

		if err := s.RemoveUser("svc", "gone-a"); err != nil {
			t.Fatal(err)
		}
		watchers.Wait()
		if t.Failed() {
			return
		}
	}
}

func TestTasksOutsideARunningSync(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "outside-a", "outside-b")
	ran := make(chan struct{})
	enqueueTest(t, s, "outside-a", func(context.Context) ([]notification.ItemResult, error) {
		return nil, errors.New("not a sync's task")
	})
	enqueueTest(t, s, "outside-a", func(context.Context) ([]notification.ItemResult, error) {
		close(ran)
		return nil, nil
	})

	s.Start()
	waitFor(t, ran, "the second task outside a sync")
	if n := countPublished("outside-a"); n != 0 {
		t.Errorf("tasks outside a sync published %d reports, want none", n)
	}

	//the sync has ended but is still active while its report is published
	ctx := userContext(t, s, "outside-b")
	var late error
	hookPublish("outside-b", func() error {
		late = s.Enqueue(ctx, "svc", "outside-b", addedTask("late"))
		return nil
	})
	_, endCall := startTestSync(t, s, "outside-b")
	endCall(nil)

	entry, err := s.findUser("svc", "outside-b")
	if err != nil {
		t.Fatal(err)
	}
	entry.mu.Lock()
	queued := len(entry.tasks)
	entry.mu.Unlock()
	if !errors.Is(late, notification.ErrSyncStopped) || queued != 0 || countPublished("outside-b") != 1 {
		t.Errorf("queueing into an ended sync returned %v, %d queued, %d reports; want it stopped, none and one", late, queued, countPublished("outside-b"))
	}
}

func TestFindUserErrors(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "find-a")
	if !s.IsUserRegistered("svc", "find-a") || s.IsUserRegistered("svc", "nobody") || s.IsUserRegistered("no-service", "find-a") {
		t.Error("only find-a on svc is registered")
	}

	for _, test := range []struct {
		service, user string
		notConnected  bool
	}{
		{"svc", "nobody", true},
		{"no-service", "find-a", false},
	} {

		queueErr := s.Enqueue(t.Context(), test.service, test.user, addedTask("1"))
		if !errors.Is(queueErr, notification.ErrSyncStopped) || errors.Is(queueErr, ErrServiceNotConnected) != test.notConnected {
			t.Errorf("%s on %s: Enqueue returned %v", test.user, test.service, queueErr)
		}

		lockErr := s.WithUserLock(test.service, test.user, func() error {
			t.Errorf("%s on %s: WithUserLock ran its function", test.user, test.service)
			return nil
		})
		syncErr := s.runSync(test.service, test.user, "manual", func(context.Context, string) error {
			t.Errorf("%s on %s: runSync started a sync", test.user, test.service)
			return nil
		})
		for name, err := range map[string]error{"WithUserLock": lockErr, "runSync": syncErr} {

			if err == nil || errors.Is(err, ErrServiceNotConnected) != test.notConnected {
				t.Errorf("%s on %s: %s returned %v", test.user, test.service, name, err)
			}
		}
	}
}

func TestListLiveSyncs(t *testing.T) {

	s, _ := newTestScheduler(t, ServiceConfig{}, "live-a", "live-b", "live-idle")
	s.RegisterService("svc2", ServiceConfig{})
	progress, endCall := startTestSync(t, s, "live-a")
	startTestSync(t, s, "live-b")
	enqueueTest(t, s, "live-a", func(context.Context) ([]notification.ItemResult, error) {
		return []notification.ItemResult{{Kind: notification.ItemAdded, Ref: "1"}, {Kind: notification.ItemUnchanged, Ref: "2"}}, nil
	})
	running, release := make(chan struct{}), make(chan struct{})
	enqueueTest(t, s, "live-a", func(context.Context) ([]notification.ItemResult, error) {
		close(running)
		<-release
		return []notification.ItemResult{{Kind: notification.ItemFailed, Ref: "3"}}, nil
	})
	endCall(nil)
	s.Start()
	waitFor(t, running, "the last task to start")

	//the queue is empty now, and the running task's result isn't recorded yet
	want := notification.LiveImport{Kind: notification.LiveImportSync, Origin: "svc", Started: progress.report.Started, Stats: notification.ImportStats{Added: 1, Unchanged: 1}}
	if live := s.ListLiveSyncs("live-a"); len(live) != 1 || live[0] != want {
		t.Errorf("live-a's imports: %+v, want only %+v", live, want)
	}

	if live := s.ListLiveSyncs("live-b"); len(live) != 1 || live[0].Stats != (notification.ImportStats{}) {
		t.Errorf("live-b's imports: %+v, want their own sync with nothing recorded", live)
	}

	if live := s.ListLiveSyncs("live-idle"); len(live) != 0 {
		t.Errorf("a user without a sync has %+v", live)
	}

	s.activeSyncs.Store(syncKey("svc2", "live-a"), newSyncProgress("svc2"))
	origins := map[string]bool{}
	for _, live := range s.ListLiveSyncs("live-a") {
		origins[live.Origin] = true
	}
	if len(origins) != 2 || !origins["svc"] || !origins["svc2"] {
		t.Errorf("origins %v, want one import per service", origins)
	}

	close(release)
	waitForSyncEnd(t, s, "live-a")
	if live := s.ListLiveSyncs("live-a"); len(live) != 1 || live[0].Origin != "svc2" {
		t.Errorf("after svc's sync ended: %+v, want only svc2's", live)
	}
}

func TestLastLiveStatsMatchTheReport(t *testing.T) {

	const user = "live-last"
	s, _ := newTestScheduler(t, ServiceConfig{}, user)
	_, endCall := startTestSync(t, s, user)
	enqueueTest(t, s, user, func(context.Context) ([]notification.ItemResult, error) {
		//one work held by three sets
		return []notification.ItemResult{
			{Kind: notification.ItemUpdated, Ref: "1"}, {Kind: notification.ItemUpdated, Ref: "1"}, {Kind: notification.ItemUnchanged, Ref: "1"},
		}, nil
	})
	enqueueTest(t, s, user, addedTask("2"))
	endCall(nil)

	var last []notification.LiveImport
	hookPublish(user, func() error {
		last = s.ListLiveSyncs(user)
		return nil
	})
	s.Start()
	report := waitForSyncEnd(t, s, user)

	want := notification.ImportStats{Added: 1, Updated: 2, Unchanged: 1}
	if len(last) != 1 || last[0].Stats != want || report.Stats() != want {
		t.Errorf("last live imports %+v, report %+v, want %+v in both", last, report.Stats(), want)
	}
}

func TestLiveStatsWhileRecording(t *testing.T) {

	const user, tasks = "live-race", 300
	s, _ := newTestScheduler(t, ServiceConfig{}, user)
	_, endCall := startTestSync(t, s, user)
	for range tasks {
		enqueueTest(t, s, user, addedTask("1"))
	}
	s.Start()

	var readers sync.WaitGroup
	for range 3 {
		readers.Go(func() {
			for last := 0; last < tasks; {

				live := s.ListLiveSyncs(user)
				if len(live) != 1 || live[0].Stats.Added < last {
					t.Errorf("%+v after %d items were added", live, last)
					return
				}
				last = live[0].Stats.Added
			}
		})
	}
	readers.Wait()
	endCall(nil)
	waitForSyncEnd(t, s, user)
}

func TestStopWakesPausedTask(t *testing.T) {

	s, stop := newTestScheduler(t, ServiceConfig{}, "stop-a", "stop-b")
	release := make(chan struct{})
	defer close(release)
	pauseErr, taskDone := pauseBesideBlockedTask(t, s, "stop-a", "stop-b", release)

	stop()

	select {
	case err := <-pauseErr:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("pause returned %v, want a cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stop never woke the paused task")
	}
	waitFor(t, taskDone, "the woken task to return")

	//the run loop is still busy with the other task, so only the real pause's unpause entry
	//waits in the queue; a cancelled task must not queue another
	ss, _ := s.service("svc")
	ss.mu.Lock()
	user := ss.byUser["stop-a"]
	ss.mu.Unlock()
	user.mu.Lock()
	queued := len(user.tasks)
	user.mu.Unlock()
	if queued != 1 {
		t.Errorf("%d entries in the stopped user's queue, want only the one unpause", queued)
	}
}

func TestCredentialFieldsMatchExternalApiKeys(t *testing.T) {

	keys := reflect.TypeFor[ExternalApiKeys]()
	names := make([]string, 0, keys.NumField())
	for i := range keys.NumField() {

		field := keys.Field(i)
		if field.Type.Kind() != reflect.String {
			t.Errorf("field %s is %s; connectedFilter and isEmpty assume strings", field.Name, field.Type)
		}

		name, _, _ := strings.Cut(field.Tag.Get("bson"), ",")
		names = append(names, name)
	}

	if !slices.Equal(names, credentialFields) {
		t.Errorf("ExternalApiKeys' bson names are %v, credentialFields is %v", names, credentialFields)
	}
}
