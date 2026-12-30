package services

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/imageset"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// CREATING A SERVICE
// This is important information on how to design a service (like the pixiv service) and what needs to be implemented for it to work with the schedulers
// 1. each service must implement the Service provider interface functions
// 2. Queue all work as tasks, with the ctx you were given, before the current one returns: a sync ends by itself once its Sync call and all of its tasks have returned. Return an error when the sync can't go on; it's marked failed, and tasks already queued still run
// 3. Each task returns the results of what it did; the scheduler records them in the sync's report
// 4. Rotation membership (AddUser/RemoveUser), periodic scheduling, and the active-sync guard are all managed centrally by the Scheduler (see RestoreAllSchedules, fireCredentialHook, fireSyncSettingsHook, RemoveService), which schedules jobs using the provider's own Sync method. OnCredentialsUpdated/OnCredentialsRemoved only need to handle service-specific state, e.g. invalidating a cached session. A service counts as connected only while at least one credential field is stored (connectedFilter); a disconnect deletes the credentials and keeps the sync data.
// 5. Each task gets a ctx: pass it to every imageset call and download, and never take imageset locks yourself. A busy library lock pauses the task while the scheduler serves other users, and removing the service cancels it. A task may call imageset.Pause(ctx) to yield on its own.

// Task is a unit of work submitted to the scheduler by a service integration.
// It returns what it did, for the sync's report; an error marks the sync failed.
// ctx is cancelled when the user's service is removed or the scheduler stops; pass
// it to every imageset call and download, so the task can pause on a busy lock or
// stop, and to Enqueue.
type Task func(ctx context.Context) ([]notification.ItemResult, error)

// publishReport stores a finished sync report; a variable so tests can record
// reports instead of writing them.
var publishReport = notification.Publish

// logRecoveredPanic recovers a panic in the goroutine it's deferred in and logs
// it with its stack. Defer it directly: recover only works there.
func logRecoveredPanic(what string) {
	if r := recover(); r != nil {
		log.Printf("------ Warning: %s panicked: %v ------\n%s", what, r, debug.Stack())
	}
}

// taskRun is one task between its start and its final event, which may pause
// several times on the way.
type taskRun struct {
	scheduler *serviceScheduler
	user      *userEntry
	ctx       context.Context
	progress  *syncProgress
	resume    chan struct{}  //the run loop signals a paused task to continue
	events    chan taskEvent //buffered, so a cancelled task's unread final event never blocks
	pauses    int            //touched only by the task's own goroutine
}

// taskEvent is what a task reports to the run loop: that it paused, or that it
// finished with these results.
type taskEvent struct {
	paused  bool
	results []notification.ItemResult
	err     error
}

// SyncFunc type is used to pass ServiceProvider.Sync(...) function between functions.
// Warning: This function should not be called outside the manager_services and periodic scheduler!
// Calling it for a service will begin the sync process for a service.
// ctx is cancelled like a Task's.
type SyncFunc func(ctx context.Context, userId string) error

// ServiceConfig defines the rate-limiting behaviour for a single API service.
type ServiceConfig struct {
	// Delay is the minimum pause enforced between consecutive requests to this service.
	Delay time.Duration
	// QueriesPerTurn is how many requests are made for one user before rotating to the next.
	QueriesPerTurn int
}

type userEntry struct {
	userId      string
	ctx         context.Context //parent of the user's task contexts
	cancel      context.CancelFunc
	tasks       []queuedTask
	queriesDone int
	mu          sync.Mutex
}

// queuedTask is a task plus the sync it was queued for (nil if none was active).
type queuedTask struct {
	task     Task
	progress *syncProgress
	run      *taskRun //set on an unpause entry: resume this paused run instead of starting task
}

// syncProgress is the in-memory report of one running sync. Tasks finish on the
// service's scheduler goroutine while Sync and RemoveUser count from others, so
// every field is guarded by mu. Once unfinished is 0, the report is never changed
// again.
type syncProgress struct {
	mu         sync.Mutex
	report     *notification.ImportReport
	unfinished int   //the Sync call and every queued, running or paused task
	err        error //what Sync and the tasks returned, joined
}

// newSyncProgress returns a sync whose Sync call is already counted.
func newSyncProgress(serviceName string) *syncProgress {
	return &syncProgress{report: notification.NewImportReport(serviceName), unfinished: 1}
}

// addTask counts a task in. It returns false once the sync has ended.
func (p *syncProgress) addTask() bool {

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unfinished == 0 {
		return false
	}
	p.unfinished++
	return true
}

// finishTask counts one task, or the Sync call, out and records what it did.
// The last one finishes the report and gets true: its caller must then call
// completeSync. ctx is the user's context; a cancelled one means the sync was
// cancelled, whatever its tasks returned.
func (p *syncProgress) finishTask(ctx context.Context, results []notification.ItemResult, err error) bool {

	p.mu.Lock()
	defer p.mu.Unlock()
	p.report.Record(results...)
	p.err = errors.Join(p.err, err)
	p.unfinished--
	if p.unfinished != 0 {
		return false
	}

	switch {
	case ctx.Err() != nil:
		p.report.Finish(notification.OutcomeCancelled, notification.ErrSyncCancelled)
	case p.err != nil:
		p.report.Finish(notification.OutcomeFailed, p.err)
	default:
		p.report.Finish(notification.OutcomeCompleted, nil)
	}
	return true
}

// liveImport returns the sync as it stands now.
func (p *syncProgress) liveImport() notification.LiveImport {

	p.mu.Lock()
	defer p.mu.Unlock()
	return notification.LiveImport{Kind: notification.LiveImportSync, Origin: p.report.Origin, Started: p.report.Started, Stats: p.report.Stats()}
}

type serviceScheduler struct {
	name      string
	config    ServiceConfig
	scheduler *Scheduler
	users     []*userEntry
	byUser    map[string]*userEntry
	mu        sync.Mutex
	lastRun   time.Time
	stop      chan struct{}
}

// ServiceProvider is implemented by every external service integration.
// Register a provider once at startup via DefaultScheduler.RegisterProvider.
type ServiceProvider interface {
	Name() string                                               //returns the name of the service
	Config() ServiceConfig                                      //returns the servie configurations used for the scheduler
	TestCredentials(userId string, creds ExternalApiKeys) error // This function checks if the credentials are valid and the service can be reached
	OnCredentialsUpdated(userId string, creds ExternalApiKeys)  //handles service-specific cleanup when a credential is changed, e.g. invalidating a cached session. Rescheduling the periodic sync is handled centrally by the Scheduler after this returns.
	OnCredentialsRemoved(userId string)                         //handles service-specific cleanup when credentials are removed, e.g. invalidating a cached session. Cancelling the periodic sync and clearing the active-sync guard is handled centrally by RemoveService.
	Sync(ctx context.Context, userId string) error              //starts the sync process of the service. Its return is not tied to the completion of the sync, which ends once every task it queued has finished.
}

// Scheduler coordinates task execution across multiple services and users,
// enforcing per-service rate limits and round-robin user rotation.
type Scheduler struct {
	services  map[string]*serviceScheduler
	mu        sync.RWMutex
	providers map[string]ServiceProvider // keyed by service name

	// baseCtx is every task's root context; Stop cancels it, waking paused tasks.
	baseCtx   context.Context
	cancelAll context.CancelFunc

	// sleeps until the soonest-due entry in periodicHeap, fires it in its own
	// goroutine, reschedules it, and goes back to sleep. This avoids spinning
	periodicMu    sync.Mutex
	periodicHeap  periodicHeap
	periodicByKey map[string]*periodicEntry // keyed by "service/userId"
	periodicWake  chan struct{}             // nudges runPeriodic when the schedule changes
	periodicStop  chan struct{}
	periodicOnce  sync.Once

	// activeSyncs guards against a second concurrent sync for the same
	// service+user, keyed by periodicKey(serviceName, userId). Held for the
	// true duration of a run (see runSync), not just until the launching call
	// returns, since a run's work may continue asynchronously after that.
	activeSyncs sync.Map

	// registrationLocks serializes AddService against RemoveService for the
	// same service+user, keyed by syncKey(serviceName, userId), so the two
	// can't interleave and leave credentials/rotation state inconsistent
	// (e.g. re-adding a user to rotation after their credentials were just
	// deleted). Values are *sync.Mutex, created lazily and never removed:
	// cardinality is bounded by distinct (service, user) pairs ever seen.
	// SetServiceSyncSchedule and finishRegistrationChangeInBackground take it too.
	registrationLocks sync.Map

	// registrationTasks counts the goroutines finishRegistrationChangeInBackground
	// started; tests wait on it.
	registrationTasks sync.WaitGroup
}

// DefaultScheduler is the package-level scheduler used by all service integrations.
var DefaultScheduler = NewScheduler()

// Start launches a background goroutine for each registered service, plus the
// single goroutine that drives all periodic jobs.
func (s *Scheduler) Start() {
	s.mu.RLock()
	for _, ss := range s.services {
		go ss.run()
	}
	s.mu.RUnlock()

	s.periodicOnce.Do(func() {
		go s.runPeriodic()
	})
}

// Stop signals all service goroutines and the periodic runner to exit, and
// cancels every task's context, which wakes paused tasks.
func (s *Scheduler) Stop() {
	s.mu.RLock()
	for _, ss := range s.services {
		close(ss.stop)
	}
	s.mu.RUnlock()

	s.cancelAll()
	close(s.periodicStop)
}

func NewScheduler() *Scheduler {
	baseCtx, cancelAll := context.WithCancel(context.Background())
	return &Scheduler{
		services:      make(map[string]*serviceScheduler),
		providers:     make(map[string]ServiceProvider),
		baseCtx:       baseCtx,
		cancelAll:     cancelAll,
		periodicByKey: make(map[string]*periodicEntry),
		periodicWake:  make(chan struct{}, 1),
		periodicStop:  make(chan struct{}),
	}
}

// service returns the serviceScheduler registered for name, if any.
func (s *Scheduler) service(name string) (*serviceScheduler, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ss, ok := s.services[name]
	return ss, ok
}

// provider returns the ServiceProvider registered for name, if any.
func (s *Scheduler) provider(name string) (ServiceProvider, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.providers[name]
	return p, ok
}

// IsRegisteredService reports whether a service provider has been registered under name.
// API handlers should use this to validate a client-supplied service name before it is
// used to build a DB field path (e.g. "services.<name>.credentials").
func (s *Scheduler) IsRegisteredService(name string) bool {
	_, ok := s.provider(name)
	return ok
}

// RegisterService registers an API service with its scheduling config.
// Must be called before Start.
func (s *Scheduler) RegisterService(name string, cfg ServiceConfig) {
	if cfg.QueriesPerTurn <= 0 {
		cfg.QueriesPerTurn = 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.services[name] = &serviceScheduler{
		name:      name,
		config:    cfg,
		scheduler: s,
		byUser:    make(map[string]*userEntry),
		stop:      make(chan struct{}),
	}
	fmt.Printf("Services: A new service \"%s\" has been Registered by the service schedule. Delay: %s, QpT: %d", name, cfg.Delay, cfg.QueriesPerTurn)
}

// RegistrationListener is notified when a user's registration in some
// service's rotation changes, so dependent state elsewhere can be kept in
// sync (e.g. tagging's computed "Untracked" tag). Owned here, not by the
// dependent package, to avoid an import cycle: services must not depend on
// its listeners. It runs under the pair's registration lock (or in the startup
// restore, before the API starts) and must not call AddService or RemoveService.
type RegistrationListener interface {
	OnServiceRegistrationChanged(userId, serviceName string) error
}

// RegistrationHook is run by finishRegistrationChange. nil is a valid, no-op default.
var RegistrationHook RegistrationListener

// AddUser adds a user to a service's round-robin rotation.
// Safe to call after Start. No-op if the user is already present.
func (s *Scheduler) AddUser(serviceName, userId string) error {
	ss, ok := s.service(serviceName)
	if !ok {
		fmt.Printf("Error: Services: failed to add user [%s] to service: %s. Service not registered", userId, serviceName)
		return fmt.Errorf("service %q not registered", serviceName)
	}

	if _, created := ss.ensureUser(userId); created {
		fmt.Printf("Services: Added user [%s] to service: %s", userId, serviceName)
	}
	return nil
}

// IsUserRegistered reports whether userId is currently in serviceName's
// rotation, i.e. has been added via AddUser (typically at credential connect
// time) and not since removed via RemoveUser.
func (s *Scheduler) IsUserRegistered(serviceName, userId string) bool {
	ss, ok := s.service(serviceName)
	if !ok {
		return false
	}
	_, exists := ss.findUser(userId)
	return exists
}

// RegisteredServiceNames returns the names of every service integration
// registered via RegisterProvider.
func (s *Scheduler) RegisteredServiceNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.providers))
	for name := range s.providers {
		names = append(names, name)
	}
	return names
}

// RemoveUser removes a user from a service's rotation and discards their queued
// tasks, each of which is finished in its sync. Cancelling the user's context
// wakes their paused tasks, which stop without writing.
func (s *Scheduler) RemoveUser(serviceName, userId string) error {
	ss, ok := s.service(serviceName)
	if !ok {
		return fmt.Errorf("service %q not registered", serviceName)
	}

	ss.mu.Lock()
	u, exists := ss.byUser[userId]
	if !exists {
		ss.mu.Unlock()
		return nil
	}
	delete(ss.byUser, userId)
	if i := slices.Index(ss.users, u); i >= 0 {
		ss.users = slices.Delete(ss.users, i, i+1)
	}

	//under ss.mu, so a task that finds its user gone also finds its context cancelled
	u.cancel()
	ss.mu.Unlock()

	//u.mu alone: it can be held for a while by WithUserLock, and ss.mu must not wait on it
	u.mu.Lock()
	dropped := u.tasks
	u.tasks = nil
	u.mu.Unlock()

	for _, entry := range dropped {
		if entry.progress != nil && entry.progress.finishTask(u.ctx, nil, nil) {
			s.completeSync(serviceName, userId, entry.progress)
		}
	}

	fmt.Printf("Services: Removed user [%s] from service: %s", userId, serviceName)
	return nil
}

// Enqueue submits a task for a user on the named service. The user must
// already be registered (via AddUser, at connect time or restore-at-startup)
// — this deliberately does not create a rotation entry on demand, so that a
// task chain continuing after RemoveUser has run (e.g. mid-sync credential
// removal) fails here instead of silently resurrecting the user into
// rotation. ctx is the context the caller was given: it fails here once
// cancelled, so a task that outlived a disconnect can't queue into the user's
// next sync. Callers should treat a failure here as "stop chaining" and return
// it. The task joins the user's active sync, unless that has already ended.
func (s *Scheduler) Enqueue(ctx context.Context, serviceName, userId string, task Task) error {
	ss, ok := s.service(serviceName)
	if !ok {
		return fmt.Errorf("service %q not registered", serviceName)
	}

	u, exists := ss.findUser(userId)
	if !exists {
		return fmt.Errorf("user %s is not registered for service %q", userId, serviceName)
	}

	var progress *syncProgress
	if active, ok := s.activeSyncs.Load(syncKey(serviceName, userId)); ok {
		progress = active.(*syncProgress)
	}

	//checked under u.mu: RemoveUser cancels first and then takes u.mu, so a task let in here is still dropped by it
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("queueing a %s task for user %s: %w", serviceName, userId, err)
	}

	if progress != nil && !progress.addTask() {
		return fmt.Errorf("queueing a %s task for user %s: the sync has already ended", serviceName, userId)
	}
	u.tasks = append(u.tasks, queuedTask{task: task, progress: progress})
	return nil
}

// WithUserLock runs fn while holding the same per-(service,user) lock that
// guards userId's task queue on serviceName. Services with their own
// per-user resource cache (e.g. an auth session) should use this to
// serialize building/storing that resource against a concurrent credential
// change, instead of introducing a separate lock — since only one sync ever
// runs per (service,user) at a time, the only real contention this creates
// is against exactly the credential-change path it's meant to guard against.
// Returns an error without calling fn if the user isn't currently registered.
func (s *Scheduler) WithUserLock(serviceName, userId string, fn func() error) error {
	ss, ok := s.service(serviceName)
	if !ok {
		return fmt.Errorf("service %q not registered", serviceName)
	}

	u, exists := ss.findUser(userId)
	if !exists {
		return fmt.Errorf("user %s is not registered for service %q", userId, serviceName)
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	return fn()
}

// RegisterProvider registers a service via its ServiceProvider interface.
func (s *Scheduler) RegisterProvider(p ServiceProvider) {
	s.RegisterService(p.Name(), p.Config())
	s.mu.Lock()
	s.providers[p.Name()] = p
	s.mu.Unlock()
}

// RestoreAllSchedules re-registers every connected user's rotation membership
// and periodic sync job for every registered provider, from what's stored in
// the database, then finishes registration changes a crash or failed hook
// interrupted, unless some provider's users couldn't be read. Every user is
// registered before any schedule is applied or change finished, since a set's
// Untracked tag reads every source's registration. Call once at startup after
// Start.
func (s *Scheduler) RestoreAllSchedules() {

	s.mu.RLock()
	ps := make([]ServiceProvider, 0, len(s.providers))
	for _, p := range s.providers {
		ps = append(ps, p)
	}
	s.mu.RUnlock()

	restored := make(map[string][]UserServices, len(ps))
	readFailed := false
	for _, p := range ps {

		docs, err := GetAllUsersWithService(p.Name())
		if err != nil {
			fmt.Printf("ERROR: Services: could not restore schedules for %s: %v\n", p.Name(), err)
			readFailed = true
			continue
		}

		for _, doc := range docs {
			_ = s.AddUser(p.Name(), doc.UserId)
		}
		restored[p.Name()] = docs
	}

	for _, p := range ps {

		docs, ok := restored[p.Name()]
		if !ok {
			continue
		}

		for _, doc := range docs {

			if err := s.applySchedule(p, doc.UserId, doc.Services[p.Name()].Sync); err != nil {
				fmt.Printf("ERROR: Services: failed to restore schedule for user: %s, service: %s: %v\n", doc.UserId, p.Name(), err)
			}
		}
		fmt.Printf("Services: restored schedules for %d user(s) on %s\n", len(docs), p.Name())
	}

	if readFailed {
		fmt.Printf("ERROR: Services: interrupted registration changes are left for the next startup, since a provider's users couldn't be read\n")
		return
	}

	for _, p := range ps {
		s.finishInterruptedRegistrations(p.Name(), restored[p.Name()])
	}
}

// finishInterruptedRegistrations runs finishRegistrationChange for every user
// whose latest recorded registration in serviceName differs from the live
// one. restored holds the users the restore registered; no record counts as
// disconnected.
func (s *Scheduler) finishInterruptedRegistrations(serviceName string, restored []UserServices) {

	latest, err := findLatestRegistrations(serviceName)
	if err != nil {
		fmt.Printf("ERROR: Services: reading %s registrations: %v\n", serviceName, err)
		return
	}

	for userId, event := range latest {

		if event.Connected != s.IsUserRegistered(serviceName, userId) {
			s.finishRegistrationChange(serviceName, userId)
		}
	}

	for _, doc := range restored {

		if _, recorded := latest[doc.UserId]; !recorded {
			s.finishRegistrationChange(serviceName, doc.UserId)
		}
	}
}

// applySchedule (re)registers userId's periodic sync job for p's service from
// the given sync settings, using p.Sync as the job function. Centralizes what
// each service previously had to wire up itself, so a schedule can never end
// up pointing at the wrong sync function.
func (s *Scheduler) applySchedule(p ServiceProvider, userId string, sync ExternalApiSync) error {
	return s.SchedulePeriodic(p.Name(), userId, sync.SyncIntervalHours, sync.LastSynced, p.Sync)
}

// SyncUser triggers an on-demand sync for userId on the named service.
func (s *Scheduler) SyncUser(serviceName, userId string) error {
	p, ok := s.provider(serviceName)
	if !ok {
		return fmt.Errorf("service %q not registered", serviceName)
	}
	return s.runSync(serviceName, userId, "manual", p.Sync)
}

// runSync launches sync for userId on serviceName: it rejects a user who isn't
// registered (ErrServiceNotConnected) before writing anything, guards against
// a second concurrent run for the same service+user, stamps LastSynced, and
// logs the launch as kind ("manual" or "periodic"). The guard is held until the
// sync call and every task it led to have finished (see completeSync).
func (s *Scheduler) runSync(serviceName, userId, kind string, sync SyncFunc) (err error) {

	ss, ok := s.service(serviceName)
	if !ok {
		return fmt.Errorf("service %q not registered", serviceName)
	}

	user, registered := ss.findUser(userId)
	if !registered {
		return fmt.Errorf("%w: %q", ErrServiceNotConnected, serviceName)
	}

	progress := newSyncProgress(serviceName)
	if _, alreadyRunning := s.activeSyncs.LoadOrStore(syncKey(serviceName, userId), progress); alreadyRunning {
		return fmt.Errorf("%w: %s sync for user %s", ErrSyncInProgress, serviceName, userId)
	}

	returned := false
	defer func() {

		//err is still nil during a panic, which would count as completed
		if !returned {
			err = errors.New("the sync panicked while starting")
		}

		if err != nil {
			fmt.Printf("ERROR: Services: starting the %s sync for user %s: %v\n", serviceName, userId, err)
		}

		if progress.finishTask(user.ctx, nil, err) {
			s.completeSync(serviceName, userId, progress)
		}
	}()

	if err := SetServiceLastSynced(userId, serviceName, time.Now()); err != nil {
		fmt.Printf("ERROR: Services: failed to record last synced for user: %s, service: %s: %v", userId, serviceName, err)
	}
	fmt.Printf("Running  [%s] sync: User : %s  Service : %s\n", kind, userId, serviceName)

	err = sync(user.ctx, userId)
	returned = true
	return err
}

// completeSync ends a sync whose last task has finished: it publishes the report,
// then releases the guard, so the sync counts as running until its report is
// stored. Called once per sync, by whoever got true from finishTask. The guard is
// released only if it still holds this sync, since a disconnect frees it early
// and a newer sync may have started.
func (s *Scheduler) completeSync(serviceName, userId string, progress *syncProgress) {

	defer s.activeSyncs.CompareAndDelete(syncKey(serviceName, userId), progress)
	fmt.Printf("Services: %s sync for user %s ended: %s\n", serviceName, userId, progress.report.Outcome)
	if err := publishReport(userId, progress.report); err != nil {
		fmt.Printf("ERROR: Services: publishing sync report for user %s: %v\n", userId, err)
	}
}

// IsSyncing reports whether a sync for userId on serviceName is currently in progress.
func (s *Scheduler) IsSyncing(serviceName, userId string) bool {
	_, syncing := s.activeSyncs.Load(syncKey(serviceName, userId))
	return syncing
}

// ListLiveImports returns userId's running syncs, one per service at most, in no
// particular order.
func (s *Scheduler) ListLiveImports(userId string) []notification.LiveImport {

	s.mu.RLock()
	defer s.mu.RUnlock()
	var live []notification.LiveImport
	for name := range s.services {

		if active, ok := s.activeSyncs.Load(syncKey(name, userId)); ok {
			live = append(live, active.(*syncProgress).liveImport())
		}
	}
	return live
}

// clearActiveSync forcibly releases the active-sync guard for a user+service
// whose credentials were removed, so a reconnected user can sync at once even
// while the cancelled sync's last task is still finishing.
func (s *Scheduler) clearActiveSync(serviceName, userId string) {
	s.activeSyncs.Delete(syncKey(serviceName, userId))
}

// registrationLock returns the mutex serializing AddService/RemoveService
// for the given service+user, creating it on first use.
func (s *Scheduler) registrationLock(serviceName, userId string) *sync.Mutex {
	lock, _ := s.registrationLocks.LoadOrStore(syncKey(serviceName, userId), &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// AddService validates creds against the service, then stores them and joins
// the user's rotation/periodic schedule. TestCredentials runs first and
// outside the registration lock, since it's a pure external check with no
// shared-state side effects and may be slow: no reason to make a concurrent
// RemoveService wait on it. This is the only path that should ever call
// AddServiceCredentials, so bad credentials can never be persisted or acted
// on by any other caller. Empty credentials are rejected. A connect that
// registers the user clears its last_synced first (keeping the interval) and
// finishes the registration change in the background.
func (s *Scheduler) AddService(serviceName, userId string, creds ExternalApiKeys) error {

	if creds.isEmpty() {
		return fmt.Errorf("%w: no credentials given", ErrCredentialTestFailed)
	}

	if err := s.TestCredentials(serviceName, userId, creds); err != nil {
		return fmt.Errorf("%w: %v", ErrCredentialTestFailed, err)
	}

	lock := s.registrationLock(serviceName, userId)
	lock.Lock()
	defer lock.Unlock()

	wasRegistered := s.IsUserRegistered(serviceName, userId)
	if !wasRegistered {

		if err := clearServiceLastSynced(userId, serviceName); err != nil {
			return err
		}
	}

	if err := AddServiceCredentials(userId, serviceName, creds); err != nil {
		return err
	}

	_ = s.AddUser(serviceName, userId)
	s.fireCredentialHook(serviceName, userId, creds)
	if !wasRegistered {
		s.finishRegistrationChangeInBackground(serviceName, userId)
	}
	return nil
}

// RemoveService cleans up a user's service. RemoveUser cancels a running sync. The
// active-sync guard is cleared last, deliberately: clearing it before
// credentials are removed would let a new SyncUser call slip through while
// reading now-stale credentials. Takes the same registration lock as
// AddService so the two can't interleave. Only the credentials are deleted;
// the sync data stays. A disconnect that unregistered the user finishes the
// registration change in the background, even when the delete failed.
func (s *Scheduler) RemoveService(serviceName, userId string) error {
	p, ok := s.provider(serviceName)
	if !ok {
		return fmt.Errorf("service %q not registered", serviceName)
	}

	lock := s.registrationLock(serviceName, userId)
	lock.Lock()
	defer lock.Unlock()

	p.OnCredentialsRemoved(userId)
	s.CancelPeriodic(serviceName, userId)
	wasRegistered := s.IsUserRegistered(serviceName, userId)
	_ = s.RemoveUser(serviceName, userId)
	err := DeleteServiceCredentials(userId, serviceName)
	if wasRegistered {
		s.finishRegistrationChangeInBackground(serviceName, userId)
	}
	s.clearActiveSync(serviceName, userId)
	return err
}

// finishRegistrationChange finishes userId's current registration in
// serviceName: a disconnect first resets the service's pending copies
// (imageset.ResetPendingImageChanges), RegistrationHook runs either way, and the
// registration is recorded only when both succeeded, so the next startup redoes
// a failed one. Failures and panics are logged. The caller holds the pair's
// registration lock, or is the startup restore.
func (s *Scheduler) finishRegistrationChange(serviceName, userId string) {

	defer logRecoveredPanic("a registration change")
	registered := s.IsUserRegistered(serviceName, userId)
	finished := true

	if !registered {

		if err := imageset.ResetPendingImageChanges(context.Background(), userId, serviceName); err != nil {
			log.Printf("------ Warning: resetting pending image changes for user [%s] service [%s]: %s ------", userId, serviceName, err)
			finished = false
		}
	}

	if RegistrationHook != nil {

		if err := RegistrationHook.OnServiceRegistrationChanged(userId, serviceName); err != nil {
			log.Printf("------ Warning: registration hook for user [%s] service [%s]: %s ------", userId, serviceName, err)
			finished = false
		}
	}

	if !finished {
		return
	}

	if err := recordRegistration(userId, serviceName, registered); err != nil {
		log.Printf("------ Warning: recording registration for user [%s] service [%s]: %s ------", userId, serviceName, err)
	}
}

// finishRegistrationChangeInBackground runs finishRegistrationChange in a
// goroutine holding the pair's registration lock, so the reset, the hook and
// the record see one registration. Called with that lock held, it starts once
// the caller releases it.
func (s *Scheduler) finishRegistrationChangeInBackground(serviceName, userId string) {

	s.registrationTasks.Add(1)
	go func() {

		defer s.registrationTasks.Done()
		lock := s.registrationLock(serviceName, userId)
		lock.Lock()
		defer lock.Unlock()
		s.finishRegistrationChange(serviceName, userId)
	}()
}

// findUser returns userId's entry in ss, if they're in the rotation.
func (ss *serviceScheduler) findUser(userId string) (*userEntry, bool) {

	ss.mu.Lock()
	defer ss.mu.Unlock()
	u, exists := ss.byUser[userId]
	return u, exists
}

// ensureUser returns the userEntry for userId within ss, creating it and
// adding it to the rotation if it doesn't already exist. The bool reports
// whether the entry was newly created.
func (ss *serviceScheduler) ensureUser(userId string) (*userEntry, bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if u, exists := ss.byUser[userId]; exists {
		return u, false
	}
	ctx, cancel := context.WithCancel(ss.scheduler.baseCtx)
	u := &userEntry{userId: userId, ctx: ctx, cancel: cancel}
	ss.users = append(ss.users, u)
	ss.byUser[userId] = u
	return u, true
}

// pauseTask is the scheduler's pause function (see imageset.WithPause), run on
// the task's goroutine: it queues an unpause entry at the front of the user's
// queue, tells the run loop the task paused, and waits until that entry comes
// round. It never pauses once cancelled or after maxTaskPauses (errTaskGaveUp).
func (run *taskRun) pauseTask(_ context.Context) error {

	if err := run.ctx.Err(); err != nil {
		return err
	}

	if run.pauses >= maxTaskPauses {
		return errTaskGaveUp
	}
	run.pauses++

	if !run.scheduler.queueAtFront(run.user, queuedTask{progress: run.progress, run: run}) {
		return context.Canceled //the user was removed
	}
	run.events <- taskEvent{paused: true}

	select {
	case <-run.resume:
		return nil
	case <-run.ctx.Done():
		return run.ctx.Err()
	}
}

// startTask runs entry's task on its own goroutine, with a context that carries
// pauseTask and is cancelled with user. The goroutine always sends exactly one
// final event; a panic is logged and becomes a failed item and the task's error
// instead of crashing the backend.
func (ss *serviceScheduler) startTask(user *userEntry, entry queuedTask) *taskRun {

	run := &taskRun{
		scheduler: ss,
		user:      user,
		ctx:       user.ctx,
		progress:  entry.progress,
		resume:    make(chan struct{}),
		events:    make(chan taskEvent, 1),
	}
	ctx := imageset.WithPause(run.ctx, run.pauseTask)

	go func() {

		var final taskEvent
		defer func() {

			if r := recover(); r != nil {
				log.Printf("------ Warning: a %s task for user [%s] panicked: %v ------\n%s", ss.name, user.userId, r, debug.Stack())
				err := fmt.Errorf("task panicked: %v", r)
				final = taskEvent{results: []notification.ItemResult{notification.FailedItem(user.userId, ss.name, bson.NilObjectID, err)}, err: err}
			}
			run.events <- final
		}()
		final.results, final.err = entry.task(ctx)
	}()
	return run
}

// queueAtFront puts entry at the front of user's queue. It returns false when
// user has since been removed or replaced by a newer entry for the same id.
func (ss *serviceScheduler) queueAtFront(user *userEntry, entry queuedTask) bool {

	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.byUser[user.userId] != user {
		return false
	}

	user.mu.Lock()
	user.tasks = append([]queuedTask{entry}, user.tasks...)
	user.mu.Unlock()
	return true
}

// endTurn moves user to the back of the rotation and resets its turn count.
func (ss *serviceScheduler) endTurn(user *userEntry) {

	ss.mu.Lock()
	defer ss.mu.Unlock()
	i := slices.Index(ss.users, user)
	if i < 0 {
		return
	}
	ss.users = append(slices.Delete(ss.users, i, i+1), user)

	user.mu.Lock()
	user.queriesDone = 0
	user.mu.Unlock()
}

// awaitFinalEvent returns run's final event, skipping any paused event sent
// before it was cancelled.
func (run *taskRun) awaitFinalEvent() taskEvent {
	for {
		if event := <-run.events; !event.paused {
			return event
		}
	}
}

// run is the service's loop: one entry at a time, it waits out Delay, starts the
// task or resumes a paused one, and waits until it pauses or finishes. A pause
// ends the user's turn; a finished task is recorded in its sync, which it may end.
func (ss *serviceScheduler) run() {
	for {
		select {
		case <-ss.stop:
			return
		default:
		}

		next, user, ok := ss.nextTask()
		if !ok {
			time.Sleep(50 * time.Millisecond)
			continue
		}

		if wait := ss.config.Delay - time.Since(ss.lastRun); wait > 0 {
			time.Sleep(wait)
		}

		var event taskEvent
		if run := next.run; run == nil {
			event = <-ss.startTask(user, next).events
		} else {

			select {
			case run.resume <- struct{}{}:
				event = <-run.events
			case event = <-run.events:
			case <-run.ctx.Done():
				event = run.awaitFinalEvent()
			}
		}
		ss.lastRun = time.Now()

		if event.paused {
			ss.endTurn(user)
			continue
		}

		if event.err != nil {
			fmt.Printf("ERROR: Services: task failed for user %s: %v\n", user.userId, event.err)
		}

		if next.progress != nil && next.progress.finishTask(user.ctx, event.results, event.err) {
			ss.scheduler.completeSync(ss.name, user.userId, next.progress)
		}
	}
}

// nextTask picks the next task from the front user.
// When a user exhausts their QueriesPerTurn quota, they are rotated to the back.
// Users with no pending tasks are skipped (and rotated past).
func (ss *serviceScheduler) nextTask() (queuedTask, *userEntry, bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()

	for range len(ss.users) {
		front := ss.users[0]
		front.mu.Lock()

		if len(front.tasks) == 0 {
			front.mu.Unlock()
			ss.users = append(ss.users[1:], ss.users[0])
			continue
		}

		next := front.tasks[0]
		front.tasks = front.tasks[1:]
		front.queriesDone++
		rotate := front.queriesDone >= ss.config.QueriesPerTurn
		if rotate {
			front.queriesDone = 0
		}
		front.mu.Unlock()

		if rotate {
			ss.users = append(ss.users[1:], ss.users[0])
		}

		return next, front, true
	}

	return queuedTask{}, nil, false
}

// fireCredentialHook runs the registered provider's service-specific
// OnCredentialsUpdated (e.g. invalidating a cached session), then
// centrally reschedules the periodic sync from the newly stored settings.
func (s *Scheduler) fireCredentialHook(serviceName, userId string, creds ExternalApiKeys) {
	p, ok := s.provider(serviceName)
	if !ok {
		return
	}
	p.OnCredentialsUpdated(userId, creds)
	s.fireSyncSettingsHook(serviceName, userId)
}

// fireSyncSettingsHook reloads userId's stored sync settings for serviceName
// and reschedules their periodic job accordingly.
func (s *Scheduler) fireSyncSettingsHook(serviceName, userId string) {
	p, ok := s.provider(serviceName)
	if !ok {
		return
	}
	sync, err := GetServiceSync(userId, serviceName)
	if err != nil {
		fmt.Printf("ERROR: Services: failed to load sync settings for user: %s, service: %s: %v\n", userId, serviceName, err)
		return
	}
	if err := s.applySchedule(p, userId, *sync); err != nil {
		fmt.Printf("ERROR: Services: failed to apply schedule for user: %s, service: %s: %v\n", userId, serviceName, err)
	}
}

// TestCredentials runs the registered provider's TestCredentials for serviceName.
func (s *Scheduler) TestCredentials(serviceName, userId string, creds ExternalApiKeys) error {
	p, ok := s.provider(serviceName)
	if !ok {
		return fmt.Errorf("no hook for testing credentials was found")
	}
	return p.TestCredentials(userId, creds)
}
