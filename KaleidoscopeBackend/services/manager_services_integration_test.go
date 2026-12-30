//go:build integration

package services

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/imageset"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// fakeProvider accepts any credentials; Sync counts its calls and queues nothing.
// sync and onRemoved replace what Sync and OnCredentialsRemoved do, if set.
type fakeProvider struct {
	name      string
	syncs     atomic.Int32
	sync      SyncFunc
	onRemoved func(userId string)
}

func (p *fakeProvider) Name() string                                  { return p.name }
func (p *fakeProvider) Config() ServiceConfig                         { return ServiceConfig{} }
func (p *fakeProvider) TestCredentials(string, ExternalApiKeys) error { return nil }
func (p *fakeProvider) OnCredentialsUpdated(string, ExternalApiKeys)  {}

func (p *fakeProvider) OnCredentialsRemoved(userId string) {
	if p.onRemoved != nil {
		p.onRemoved(userId)
	}
}

func (p *fakeProvider) Sync(ctx context.Context, userId string) error {
	p.syncs.Add(1)
	if p.sync != nil {
		return p.sync(ctx, userId)
	}
	return nil
}

// newUserApp returns a fiber app whose first middleware sets UserID to userID,
// as authutil.AuthSessionToken does. Immutable is on, as in main's appConfig.
func newUserApp(userID string) *fiber.App {

	app := fiber.New(fiber.Config{Immutable: true})
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("UserID", userID)
		return c.Next()
	})
	return app
}

// sendForm sends a form-encoded request to app and returns the response's status and body.
func sendForm(t *testing.T, app *fiber.App, method, target, form string) (int, string) {

	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestUnconnectedSyncActionsRejected(t *testing.T) {

	useServicesTestDatabase(t)
	const service, u, w = "fake3", "sync-user-u", "sync-user-w"
	provider := &fakeProvider{name: service}
	DefaultScheduler.RegisterProvider(provider)
	t.Cleanup(func() {
		DefaultScheduler.CancelPeriodic(service, u)
		DefaultScheduler.RemoveUser(service, u)
	})

	kept := bson.M{"user_id": w, "services": bson.M{service: bson.M{"sync": bson.M{
		"sync_interval_hours": int64(24),
		"last_synced":         time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
	}}}}
	if _, err := ServicesDb.InsertOne(context.Background(), kept); err != nil {
		t.Fatal(err)
	}

	app := newUserApp(u)
	app.Post("/api/service/:name/syncSchedule", SetServiceSyncSchedule)
	app.Post("/api/service/:name/sync", SyncService)
	schedule, syncNow := "/api/service/"+service+"/syncSchedule", "/api/service/"+service+"/sync"

	hasDocument := func() bool {

		t.Helper()
		n, err := ServicesDb.CountDocuments(context.Background(), bson.M{"user_id": u})
		if err != nil {
			t.Fatal(err)
		}
		return n > 0
	}

	if status, _ := sendForm(t, app, "POST", schedule, "sync_interval_hours=24"); status != fiber.StatusNotFound || hasDocument() {
		t.Errorf("a: a schedule change for an unconnected user answered %d, document stored %t; want 404 and none", status, hasDocument())
	}

	if status, _ := sendForm(t, app, "POST", syncNow, ""); status != fiber.StatusNotFound || hasDocument() || DefaultScheduler.IsSyncing(service, u) {
		t.Errorf("b: a sync for an unconnected user answered %d, document stored %t, guard held %t; want 404, none and free",
			status, hasDocument(), DefaultScheduler.IsSyncing(service, u))
	}

	if err := AddServiceCredentials(u, service, ExternalApiKeys{Key1: "k"}); err != nil {
		t.Fatal(err)
	}

	if err := DefaultScheduler.AddUser(service, u); err != nil {
		t.Fatal(err)
	}

	if status, _ := sendForm(t, app, "POST", schedule, "sync_interval_hours=24"); status != fiber.StatusOK {
		t.Errorf("c: a schedule change for a connected user answered %d, want 200", status)
	} else if entry := loadServiceEntry(t, u, service); entry == nil || entry.Sync.SyncIntervalHours != 24 {
		t.Errorf("c: stored entry %+v, want interval 24", entry)
	}

	if status, _ := sendForm(t, app, "POST", syncNow, ""); status != fiber.StatusAccepted {
		t.Errorf("d: a sync for a connected user answered %d, want 202", status)
	}

	if entry := loadServiceEntry(t, u, service); entry == nil || entry.Sync.LastSynced.IsZero() || provider.syncs.Load() != 1 {
		t.Errorf("d: entry %+v, syncs %d; want last synced stamped and one sync", entry, provider.syncs.Load())
	}

	keptApp := newUserApp(w)
	keptApp.Get("/api/service/:name/syncSchedule", GetServiceSyncInfo)
	status, body := sendForm(t, keptApp, "GET", schedule, "")
	if status != fiber.StatusOK || !strings.Contains(body, `"sync_interval_hours":24`) || !strings.Contains(body, "2026-11-01T12:00:00Z") {
		t.Errorf("e: sync info for a disconnected user answered %d %s, want 200 with the kept interval and last synced", status, body)
	}
}

func TestSyncCallIsCounted(t *testing.T) {

	useServicesTestDatabase(t)
	const service, u, other = "fake", "call-user-u", "call-user-other"
	provider := &fakeProvider{name: service}
	s := NewScheduler()
	s.RegisterProvider(provider)
	for _, user := range []string{u, other} {
		if err := s.AddUser(service, user); err != nil {
			t.Fatal(err)
		}
	}
	s.Start()
	t.Cleanup(s.Stop)

	//the first task has been counted out once the other user's task runs, all before the call returns
	outlivesItsTask := func(ctx context.Context, userId string) error {

		if err := s.Enqueue(ctx, service, userId, addedTask("1")); err != nil {
			return err
		}

		waitUntil(t, func() bool {
			value, _ := s.activeSyncs.Load(syncKey(service, userId))
			progress := value.(*syncProgress)
			progress.mu.Lock()
			defer progress.mu.Unlock()
			return len(progress.report.Added) == 1
		}, "the first task")

		//one more task through the loop, so an early end would have been published by now
		entry, err := s.findUser(service, other)
		if err != nil {
			return err
		}

		ran := make(chan struct{})
		err = s.Enqueue(entry.ctx, service, other, func(context.Context) ([]notification.ItemResult, error) {
			close(ran)
			return nil, nil
		})
		if err != nil {
			return err
		}
		waitFor(t, ran, "the other user's task")

		if !s.IsSyncing(service, userId) || countPublished(userId) != 0 {
			t.Error("the sync ended before its Sync call returned")
		}
		return nil
	}

	for _, test := range []struct {
		name    string
		sync    SyncFunc
		outcome notification.Outcome
		reason  string
		added   int
	}{
		{"queues nothing", nil, notification.OutcomeCompleted, "", 0},
		{"returns an error", func(context.Context, string) error { return notification.ErrServiceSignIn }, notification.OutcomeFailed, notification.ErrServiceSignIn.Error(), 0},
		{"panics", func(context.Context, string) error { panic("a bug in Sync") }, notification.OutcomeFailed, "server error", 0},
		{"outlives its first task", outlivesItsTask, notification.OutcomeCompleted, "", 1},
	} {

		resetPublished(u)
		provider.sync = test.sync
		var err error
		panicked := func() (panicked bool) {
			defer func() { panicked = recover() != nil }()
			err = s.SyncUser(service, u)
			return
		}()

		if errors.Is(err, ErrSyncInProgress) {
			t.Fatalf("%s: refused, so the sync before it was never released", test.name)
		}

		if panicked != (test.name == "panics") || (err != nil) != (test.name == "returns an error") {
			t.Errorf("%s: SyncUser panicked %t and returned %v", test.name, panicked, err)
		}

		report := lastPublished(u)
		if countPublished(u) != 1 || report == nil || s.IsSyncing(service, u) {
			t.Fatalf("%s: %d reports, still active %t; want one and the sync released", test.name, countPublished(u), s.IsSyncing(service, u))
		}

		if report.Origin != service || report.Outcome != test.outcome || report.Error != test.reason || len(report.Added) != test.added {
			t.Errorf("%s: report %+v, want %s with %q and %d added items", test.name, report, test.outcome, test.reason, test.added)
		}
	}
}

func TestSyncStartedDuringDisconnect(t *testing.T) {

	useServicesTestDatabase(t)
	const service, u = "fake", "during-user-u"
	resetPublished(u)
	provider := &fakeProvider{name: service}
	s := NewScheduler()
	s.RegisterProvider(provider)
	if err := s.AddService(service, u, ExternalApiKeys{Key1: "k"}); err != nil {
		t.Fatal(err)
	}
	s.registrationTasks.Wait()

	//the scheduler isn't started, so the sync's task is still queued when RemoveUser runs
	provider.sync = func(ctx context.Context, userId string) error {
		return s.Enqueue(ctx, service, userId, addedTask("never runs"))
	}
	provider.onRemoved = func(userId string) {
		if err := s.SyncUser(service, userId); err != nil {
			t.Errorf("starting the sync: %v", err)
		}
	}

	if err := s.RemoveService(service, u); err != nil {
		t.Fatal(err)
	}
	s.registrationTasks.Wait()

	expectCancelled(t, u, 0)
	if provider.syncs.Load() != 1 || s.IsSyncing(service, u) {
		t.Errorf("%d syncs started, still active %t; want one, released", provider.syncs.Load(), s.IsSyncing(service, u))
	}
}

func TestLiveSyncsRoute(t *testing.T) {

	useServicesTestDatabase(t)
	const service, u, w, idle = "fake", "live-route-u", "live-route-w", "live-route-idle"
	resetPublished(u, w)
	oldScheduler, s := DefaultScheduler, NewScheduler()
	DefaultScheduler = s
	var syncs sync.WaitGroup
	t.Cleanup(func() {
		syncs.Wait()
		s.Stop()
		DefaultScheduler = oldScheduler
	})

	//each user's sync adds as many items as set here, and its Sync call returns on release
	items := map[string]int{u: 2, w: 1}
	released, release := make(map[string]context.Context), make(map[string]context.CancelFunc)
	for user := range items {
		released[user], release[user] = context.WithCancel(t.Context())
	}

	s.RegisterProvider(&fakeProvider{name: service, sync: func(ctx context.Context, userId string) error {

		for range items[userId] {
			if err := s.Enqueue(ctx, service, userId, addedTask("1")); err != nil {
				return err
			}
		}
		<-released[userId].Done()
		return nil
	}})
	s.Start()

	get := func(user string) (body string, imports []notification.LiveImport) {

		t.Helper()
		app := newUserApp(user)
		app.Get("/api/notifications/liveimports", GetLiveSyncsMiddleWare, notification.GetLiveImports)
		status, body := sendForm(t, app, "GET", "/api/notifications/liveimports", "")
		var response struct {
			Imports []notification.LiveImport `json:"imports"`
		}
		if err := json.Unmarshal([]byte(body), &response); status != fiber.StatusOK || err != nil {
			t.Fatalf("%s: %d %s, %v", user, status, body, err)
		}
		return body, response.Imports
	}

	for _, user := range []string{u, w} {
		if err := s.AddUser(service, user); err != nil {
			t.Fatal(err)
		}
		syncs.Go(func() { s.SyncUser(service, user) })
	}

	for _, user := range []string{u, w} {

		waitUntil(t, func() bool {
			_, imports := get(user)
			return len(imports) == 1 && imports[0].Stats.Added == items[user]
		}, "the items of "+user)

		body, imports := get(user)
		if imports[0].Kind != notification.LiveImportSync || imports[0].Origin != service || imports[0].Started.IsZero() {
			t.Errorf("%s: %+v", user, imports[0])
		}

		if strings.Contains(body, "live-route") {
			t.Errorf("%s: the response holds a user ID: %s", user, body)
		}
	}

	if body, _ := get(idle); body != `{"imports":[]}` {
		t.Errorf("a user without a sync gets %s", body)
	}

	release[u]()
	waitUntil(t, func() bool { return !s.IsSyncing(service, u) }, "u's sync to end")
	if _, imports := get(u); len(imports) != 0 {
		t.Errorf("u's ended sync is still listed: %+v", imports)
	}

	if _, imports := get(w); len(imports) != 1 {
		t.Errorf("w has %+v after u's sync ended, want their own sync", imports)
	}
}

func TestEndedSyncsAreNotLive(t *testing.T) {

	useServicesTestDatabase(t)
	const service, u = "fake", "live-ended-user"
	resetPublished(u)
	provider := &fakeProvider{name: service}
	s := NewScheduler()
	s.RegisterProvider(provider)
	s.Start()
	t.Cleanup(s.Stop)

	connect := func() {

		t.Helper()
		if err := s.AddService(service, u, ExternalApiKeys{Key1: "k"}); err != nil {
			t.Fatal(err)
		}
		s.registrationTasks.Wait()
	}
	connect()

	var lastStarted time.Time
	for _, test := range []struct {
		outcome notification.Outcome
		taskErr error
	}{
		{notification.OutcomeCompleted, nil},
		{notification.OutcomeFailed, errors.New("a task failed")},
		{notification.OutcomeCancelled, nil},
		{notification.OutcomeCompleted, nil},
	} {

		resetPublished(u)
		running, release := make(chan struct{}), make(chan struct{})
		provider.sync = func(ctx context.Context, userId string) error {
			return s.Enqueue(ctx, service, userId, func(context.Context) ([]notification.ItemResult, error) {
				close(running)
				<-release
				return nil, test.taskErr
			})
		}

		//Windows moves its clock in steps, so two syncs could start at the same time
		waitUntil(t, func() bool { return time.Now().After(lastStarted) }, "the clock to move")
		if err := s.SyncUser(service, u); err != nil {
			t.Fatalf("%s: %v", test.outcome, err)
		}
		waitFor(t, running, "the sync's task")

		live := s.ListLiveSyncs(u)
		if len(live) != 1 || !live[0].Started.After(lastStarted) {
			t.Fatalf("%s: running syncs %+v, want one started after %v", test.outcome, live, lastStarted)
		}
		lastStarted = live[0].Started

		//a disconnect takes the sync off the list before its running task ends
		if test.outcome == notification.OutcomeCancelled {
			if err := s.RemoveService(service, u); err != nil {
				t.Fatal(err)
			}
			if live := s.ListLiveSyncs(u); len(live) != 0 {
				t.Errorf("%+v is listed after a disconnect", live)
			}
		}

		close(release)
		waitUntil(t, func() bool { return countPublished(u) == 1 && !s.IsSyncing(service, u) }, "the sync to end")
		if report := lastPublished(u); report.Outcome != test.outcome {
			t.Errorf("the sync ended as %s, want %s", report.Outcome, test.outcome)
		}

		if live := s.ListLiveSyncs(u); len(live) != 0 {
			t.Errorf("a %s sync is still listed: %+v", test.outcome, live)
		}

		if test.outcome == notification.OutcomeCancelled {
			connect()
		}
	}
}

// listenerCall is what fakeListener saw at one call.
type listenerCall struct {
	user, service  string
	registered     map[string]bool //the user's registration in each of the listener's services
	hadCredentials bool
}

// fakeListener records each call. For a user set by setMode it fails, panics,
// or signals blocked and waits for release to close.
type fakeListener struct {
	scheduler *Scheduler
	services  []string
	blocked   chan struct{}
	release   chan struct{}

	mu    sync.Mutex
	modes map[string]string
	calls []listenerCall
}

func (l *fakeListener) OnServiceRegistrationChanged(userId, serviceName string) error {

	call := listenerCall{user: userId, service: serviceName, registered: make(map[string]bool)}
	for _, name := range l.services {
		call.registered[name] = l.scheduler.IsUserRegistered(name, userId)
	}

	_, err := GetServiceCredentials(userId, serviceName)
	call.hadCredentials = err == nil

	l.mu.Lock()
	l.calls = append(l.calls, call)
	mode := l.modes[userId]
	l.mu.Unlock()

	switch mode {
	case "fail":
		return errors.New("the listener failed")
	case "panic":
		panic("a bug in the listener")
	case "block":
		l.blocked <- struct{}{}
		<-l.release
	}
	return nil
}

// setMode makes the listener "fail", "panic" or "block" for user; "" restores it.
func (l *fakeListener) setMode(user, mode string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.modes[user] = mode
}

func (l *fakeListener) callsFor(user string) []listenerCall {

	l.mu.Lock()
	defer l.mu.Unlock()
	var calls []listenerCall
	for _, call := range l.calls {
		if call.user == user {
			calls = append(calls, call)
		}
	}
	return calls
}

// installFakeListener sets RegistrationHook to a fakeListener reporting
// registrations in services on s, until the test ends.
func installFakeListener(t *testing.T, s *Scheduler, services ...string) *fakeListener {

	t.Helper()
	l := &fakeListener{scheduler: s, services: services, blocked: make(chan struct{}, 1), release: make(chan struct{}), modes: make(map[string]string)}
	old := RegistrationHook
	RegistrationHook = l
	t.Cleanup(func() { RegistrationHook = old })
	return l
}

func storeRegistrationEvent(t *testing.T, userID, service string, connected bool, at time.Time) {

	t.Helper()
	event := registrationEvent{UserId: userID, Service: service, Connected: connected, At: at}
	if _, err := RegistrationsDb.InsertOne(context.Background(), event); err != nil {
		t.Fatal(err)
	}
}

func countRegistrationEvents(t *testing.T, userID string) int {

	t.Helper()
	n, err := RegistrationsDb.CountDocuments(context.Background(), bson.M{"user_id": userID})
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

func TestServiceChangesRecordRegistration(t *testing.T) {

	useServicesTestDatabase(t)
	const service, u, v, w = "fake", "change-user-u", "change-user-v", "change-user-w"
	s := NewScheduler()
	s.RegisterProvider(&fakeProvider{name: service})
	listener := installFakeListener(t, s, service)
	creds := ExternalApiKeys{Key1: "k"}

	latest := func(user string) (registrationEvent, bool) {

		t.Helper()
		events, err := findLatestRegistrations(service)
		if err != nil {
			t.Fatal(err)
		}
		event, ok := events[user]
		return event, ok
	}

	change := func(step string, run func() error) {

		t.Helper()
		if err := run(); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		s.registrationTasks.Wait()
	}

	//U starts as a disconnect leaves it: sync data only
	t1 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	kept := bson.M{"user_id": u, "services": bson.M{service: bson.M{"sync": bson.M{"sync_interval_hours": int64(24), "last_synced": t1}}}}
	if _, err := ServicesDb.InsertOne(context.Background(), kept); err != nil {
		t.Fatal(err)
	}

	change("a", func() error { return s.AddService(service, u, creds) })
	calls := listener.callsFor(u)
	if len(calls) != 1 || !calls[0].registered[service] || !calls[0].hadCredentials {
		t.Errorf("a: listener calls %+v, want one with U registered and the credentials stored", calls)
	}

	if event, ok := latest(u); !ok || !event.Connected {
		t.Errorf("a: latest event %+v (found %t), want connected", event, ok)
	}

	if entry := loadServiceEntry(t, u, service); entry == nil || !entry.Sync.LastSynced.IsZero() || entry.Sync.SyncIntervalHours != 24 {
		t.Errorf("a: entry %+v, want last synced cleared and the interval kept", entry)
	}

	t2 := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	if err := SetServiceLastSynced(u, service, t2); err != nil {
		t.Fatal(err)
	}

	change("b", func() error { return s.AddService(service, u, creds) })
	if n := len(listener.callsFor(u)); n != 1 || countRegistrationEvents(t, u) != 1 {
		t.Errorf("b: %d listener calls, %d events; want a connect while connected to add neither", n, countRegistrationEvents(t, u))
	}

	if entry := loadServiceEntry(t, u, service); entry == nil || !entry.Sync.LastSynced.Equal(t2) {
		t.Errorf("b: entry %+v, want last synced kept at %v", entry, t2)
	}

	change("c", func() error { return s.RemoveService(service, u) })
	calls = listener.callsFor(u)
	if len(calls) != 2 || calls[1].registered[service] || calls[1].hadCredentials {
		t.Errorf("c: listener calls %+v, want a second one with U unregistered and the credentials gone", calls)
	}

	if event, ok := latest(u); !ok || event.Connected {
		t.Errorf("c: latest event %+v (found %t), want disconnected", event, ok)
	}

	listener.setMode(u, "fail")
	change("d", func() error { return s.AddService(service, u, creds) })
	if event, _ := latest(u); event.Connected || !s.IsUserRegistered(service, u) {
		t.Errorf("d: latest connected %t, registered %t; want the failed hook left unrecorded on a registered user", event.Connected, s.IsUserRegistered(service, u))
	}

	listener.setMode(u, "panic")
	change("e", func() error { return s.RemoveService(service, u) })
	if n := countRegistrationEvents(t, u); n != 2 {
		t.Errorf("e: %d events, want the panicking hook to add none", n)
	}

	if err := s.AddService(service, v, ExternalApiKeys{}); !errors.Is(err, ErrCredentialTestFailed) {
		t.Errorf("f: empty credentials returned %v, want ErrCredentialTestFailed", err)
	}

	s.registrationTasks.Wait()
	if loadServiceEntry(t, v, service) != nil || s.IsUserRegistered(service, v) || len(listener.callsFor(v)) != 0 {
		t.Error("f: empty credentials stored an entry, registered V or ran the listener")
	}

	change("g setup", func() error { return s.AddService(service, w, creds) })
	listener.setMode(w, "block")
	removed := make(chan error, 1)
	go func() { removed <- s.RemoveService(service, w) }()
	select {
	case err := <-removed:
		if err != nil {
			t.Fatalf("g: disconnecting W: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("g: the disconnect waited for its bookkeeping")
	}

	waitFor(t, listener.blocked, "the disconnect's hook")
	listener.setMode(w, "")
	added := make(chan error, 1)
	go func() { added <- s.AddService(service, w, creds) }()
	var addErr error
	addReturned := false
	select {
	case addErr = <-added:
		addReturned = true
		t.Error("g: the reconnect finished while the disconnect's bookkeeping held the lock")
	case <-time.After(200 * time.Millisecond):
	}

	close(listener.release)
	if !addReturned {
		addErr = <-added
	}

	if addErr != nil {
		t.Fatalf("g: reconnecting W: %v", addErr)
	}
	s.registrationTasks.Wait()

	cursor, err := RegistrationsDb.Find(context.Background(), bson.M{"user_id": w}, options.Find().SetSort(bson.D{{Key: "at", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		t.Fatal(err)
	}

	var events []registrationEvent
	if err := cursor.All(context.Background(), &events); err != nil {
		t.Fatal(err)
	}

	if len(events) != 3 || !events[0].Connected || events[1].Connected || !events[2].Connected {
		t.Errorf("g: W's events %+v, want connected, disconnected, connected", events)
	}

	calls = listener.callsFor(w)
	if len(calls) != 3 || calls[1].registered[service] || !calls[2].registered[service] {
		t.Errorf("g: W's listener calls %+v, want the disconnect's unregistered and the reconnect's registered", calls)
	}
}

func TestRestoreFinishesInterruptedRegistrations(t *testing.T) {

	useServicesTestDatabase(t)
	const fake, fake2 = "fake", "fake2"
	t1, t2 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	connected := bson.M{"credentials": bson.M{"key1": "k"}}
	syncOnly := bson.M{"sync": bson.M{"last_synced": t1}}

	store := func(user string, entries bson.M) {

		t.Helper()
		if _, err := ServicesDb.InsertOne(context.Background(), bson.M{"user_id": user, "services": entries}); err != nil {
			t.Fatal(err)
		}
	}

	store("A", bson.M{fake: connected})
	storeRegistrationEvent(t, "A", fake, true, t1)
	store("B", bson.M{fake: connected})
	store("C", bson.M{fake: syncOnly})
	storeRegistrationEvent(t, "C", fake, true, t1)
	storeRegistrationEvent(t, "C2", fake, true, t1)
	store("D", bson.M{fake2: connected})
	storeRegistrationEvent(t, "D", fake, false, t1)
	storeRegistrationEvent(t, "D", fake2, true, t2)
	store("E", bson.M{fake: syncOnly})
	store("F", bson.M{fake: connected})
	storeRegistrationEvent(t, "F", fake, false, t1)
	storeRegistrationEvent(t, "G", fake, true, t1)
	storeRegistrationEvent(t, "G", fake, false, t2)
	store("H", bson.M{fake: connected})
	store("X", bson.M{fake: connected, fake2: connected})
	storeRegistrationEvent(t, "X", fake2, true, t1)
	store("Y", bson.M{fake: connected, fake2: connected})
	storeRegistrationEvent(t, "Y", fake, true, t1)

	s := NewScheduler()
	s.RegisterProvider(&fakeProvider{name: fake})
	s.RegisterProvider(&fakeProvider{name: fake2})
	listener := installFakeListener(t, s, fake, fake2)
	listener.setMode("H", "fail")
	s.RestoreAllSchedules()

	latest := func(user, service string) (registrationEvent, bool) {

		t.Helper()
		events, err := findLatestRegistrations(service)
		if err != nil {
			t.Fatal(err)
		}
		event, ok := events[user]
		return event, ok
	}

	//one listener call for service that saw registered, and a latest event matching it
	finished := func(user, service string, registered bool) {

		t.Helper()
		calls := listener.callsFor(user)
		if len(calls) != 1 || calls[0].service != service || calls[0].registered[service] != registered {
			t.Errorf("%s: listener calls %+v, want one for %s with registered %t", user, calls, service, registered)
		}

		if event, ok := latest(user, service); !ok || event.Connected != registered {
			t.Errorf("%s: latest %s event %+v (found %t), want connected %t", user, service, event, ok, registered)
		}
	}

	for _, user := range []string{"A", "D", "E", "G"} {
		if calls := listener.callsFor(user); len(calls) != 0 {
			t.Errorf("%s: listener calls %+v, want none", user, calls)
		}
	}

	finished("B", fake, true)
	finished("C", fake, false)
	finished("C2", fake, false)
	finished("F", fake, true)

	if s.IsUserRegistered(fake, "E") || countRegistrationEvents(t, "E") != 0 {
		t.Error("E: an entry without credentials was registered or recorded")
	}

	if calls := listener.callsFor("H"); len(calls) != 1 || countRegistrationEvents(t, "H") != 0 {
		t.Errorf("H: listener calls %+v, %d events; want one call and no event", calls, countRegistrationEvents(t, "H"))
	}

	for _, check := range []struct{ user, service string }{{"X", fake}, {"Y", fake2}} {

		calls := listener.callsFor(check.user)
		if len(calls) != 1 || calls[0].service != check.service || !calls[0].registered[fake] || !calls[0].registered[fake2] {
			t.Errorf("%s: listener calls %+v, want one for %s with both providers registered", check.user, calls, check.service)
		}
	}
}

func TestRestoreSkipsFinishingAfterFailedRead(t *testing.T) {

	useServicesTestDatabase(t)
	storeRegistrationEvent(t, "C", "fake", true, time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))

	//a disconnected client fails every read
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}

	if err := client.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}

	oldServices := ServicesDb
	ServicesDb = client.Database("unreachable").Collection("services")
	t.Cleanup(func() { ServicesDb = oldServices })

	s := NewScheduler()
	s.RegisterProvider(&fakeProvider{name: "fake"})
	listener := installFakeListener(t, s, "fake")
	s.RestoreAllSchedules()

	if calls := listener.callsFor("C"); len(calls) != 0 || countRegistrationEvents(t, "C") != 1 {
		t.Errorf("listener calls %+v, %d events; want no finishing after a failed read", calls, countRegistrationEvents(t, "C"))
	}
}

func TestDisconnectResetsPendingCopies(t *testing.T) {

	useServicesTestDatabase(t)
	ctx := context.Background()
	const service, u = "fake", "reset-user-u"
	s := NewScheduler()
	s.RegisterProvider(&fakeProvider{name: service})
	listener := installFakeListener(t, s, service)
	creds := ExternalApiKeys{Key1: "k"}

	change := func(step string, run func() error) {

		t.Helper()
		if err := run(); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		s.registrationTasks.Wait()
	}

	//stores a set of u's holding one copy of the service in state
	storeCopy := func(sourceID string, state imageset.ImageChangeState) bson.ObjectID {

		t.Helper()
		set := imageset.ImageSetMongo{ID: bson.NewObjectID(), KscopeUserId: u, Sources: []imageset.SourceInfo{{Name: service, SourceID: sourceID, ImageChangeState: state}}}
		if _, err := imageset.Collection.InsertOne(ctx, set); err != nil {
			t.Fatal(err)
		}
		return set.ID
	}

	stateOf := func(setID bson.ObjectID) imageset.ImageChangeState {

		t.Helper()
		var set imageset.ImageSetMongo
		if err := imageset.Collection.FindOne(ctx, bson.M{"_id": setID}).Decode(&set); err != nil {
			t.Fatal(err)
		}
		return set.Sources[0].ImageChangeState
	}

	disconnected := func() bool {

		t.Helper()
		events, err := findLatestRegistrations(service)
		if err != nil {
			t.Fatal(err)
		}
		event, ok := events[u]
		return ok && !event.Connected
	}

	//a. a disconnect resets the pending copy and invalidates its notification, keeping the declined copy
	change("a connect", func() error { return s.AddService(service, u, creds) })
	pendingSet, declinedSet := storeCopy("1", imageset.ImageChangePending), storeCopy("2", imageset.ImageChangeDeclined)
	key := notification.PendingUpdateKey{SetID: pendingSet, Service: service, SourceID: "1"}
	if err := notification.Publish(u, notification.PendingImageUpdate{PendingUpdateKey: key}); err != nil {
		t.Fatal(err)
	}

	change("a", func() error { return s.RemoveService(service, u) })
	if pending, declined := stateOf(pendingSet), stateOf(declinedSet); pending != imageset.ImageChangeNone || declined != imageset.ImageChangeDeclined {
		t.Errorf("a: the pending copy is %q and the declined one %q, want none and declined", pending, declined)
	}

	var stored notification.Notification
	if err := notification.Collection.FindOne(ctx, bson.M{"payload.set_id": pendingSet}).Decode(&stored); err != nil || stored.Status != notification.StatusInvalid {
		t.Errorf("a: the notification is %q (%v), want invalid", stored.Status, err)
	}

	if !disconnected() || len(listener.callsFor(u)) != 2 {
		t.Errorf("a: latest event disconnected %t, %d listener calls; want disconnected and 2 calls", disconnected(), len(listener.callsFor(u)))
	}

	//b. a connect resets nothing
	reconnectSet := storeCopy("3", imageset.ImageChangePending)
	change("b", func() error { return s.AddService(service, u, creds) })
	if got := stateOf(reconnectSet); got != imageset.ImageChangePending {
		t.Errorf("b: after a connect the pending copy is %q, want pending", got)
	}

	//c. a failed reset still runs the hook but records nothing, and the restore finishes it
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}

	if err := client.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}

	sets := imageset.Collection
	imageset.Collection = client.Database("unreachable").Collection("imagesets")
	change("c", func() error { return s.RemoveService(service, u) })
	imageset.Collection = sets

	if n := countRegistrationEvents(t, u); n != 3 || len(listener.callsFor(u)) != 4 {
		t.Errorf("c: %d events, %d listener calls; want the failed reset unrecorded (3 events) and the hook run (4 calls)", n, len(listener.callsFor(u)))
	}

	restored := NewScheduler()
	restored.RegisterProvider(&fakeProvider{name: service})
	restored.RestoreAllSchedules()
	if got := stateOf(reconnectSet); got != imageset.ImageChangeNone || !disconnected() {
		t.Errorf("c: after the restore the pending copy is %q and the latest event disconnected %t, want none and true", got, disconnected())
	}
}
