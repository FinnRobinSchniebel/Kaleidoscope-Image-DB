//go:build integration

package services

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/imageset"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/testdb"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// useServicesTestDatabase points ServicesDb, RegistrationsDb, and the image set
// and notification collections a disconnect's reset writes, at a throwaway
// database until the test ends.
func useServicesTestDatabase(t *testing.T) {

	t.Helper()
	db := testdb.CreateDatabase(t)
	oldServices, oldRegistrations, oldSets, oldNotifications := ServicesDb, RegistrationsDb, imageset.Collection, notification.Collection
	ServicesDb, RegistrationsDb = db.Collection("services"), db.Collection("serviceRegistrations")
	imageset.Collection, notification.Collection = db.Collection("imagesets"), db.Collection("notifications")
	t.Cleanup(func() {
		ServicesDb, RegistrationsDb, imageset.Collection, notification.Collection = oldServices, oldRegistrations, oldSets, oldNotifications
	})
}

// loadServiceEntry returns userID's stored service entry, or nil when there is none.
func loadServiceEntry(t *testing.T, userID, service string) *ServiceEntry {

	t.Helper()
	entry, err := GetServiceEntry(userID, service)
	if errors.Is(err, ErrServiceNotConnected) {
		return nil
	}

	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestConnectionNeedsCredentials(t *testing.T) {

	useServicesTestDatabase(t)
	const service = "fake"
	sync := bson.M{"sync_interval_hours": int64(24), "last_synced": time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)}
	entry := func(fields bson.M) bson.M { return bson.M{service: fields} }

	docs := []any{
		bson.M{"user_id": "P", "services": entry(bson.M{"credentials": bson.M{"key1": "k"}, "sync": sync})},
		bson.M{"user_id": "Q", "services": entry(bson.M{"credentials": bson.M{"username": "u"}})},
		bson.M{"user_id": "R", "services": entry(bson.M{"sync": sync})},
		bson.M{"user_id": "S", "services": entry(bson.M{"credentials": bson.M{"key1": "", "key2": "", "username": "", "password": ""}})},
		bson.M{"user_id": "N", "services": entry(bson.M{"credentials": nil})},
		bson.M{"user_id": "T", "services": bson.M{}},
	}
	if _, err := ServicesDb.InsertMany(context.Background(), docs); err != nil {
		t.Fatal(err)
	}

	connected, err := GetAllUsersWithService(service)
	if err != nil {
		t.Fatal(err)
	}

	var ids []string
	for _, doc := range connected {
		ids = append(ids, doc.UserId)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"P", "Q"}) {
		t.Errorf("a: connected users %v, want [P Q]", ids)
	}

	if creds, err := GetServiceCredentials("P", service); err != nil || creds.Key1 != "k" {
		t.Errorf("b: P's credentials %+v, %v; want key1 k", creds, err)
	}

	if creds, err := GetServiceCredentials("Q", service); err != nil || creds.UserName != "u" {
		t.Errorf("b: Q's credentials %+v, %v; want username u", creds, err)
	}

	for _, user := range []string{"R", "S", "N"} {
		if _, err := GetServiceCredentials(user, service); !errors.Is(err, ErrServiceNotConnected) {
			t.Errorf("b: %s's credentials error %v, want ErrServiceNotConnected", user, err)
		}
	}

	before := loadServiceEntry(t, "P", service)
	if err := DeleteServiceCredentials("P", service); err != nil {
		t.Fatalf("c: deleting P's credentials: %v", err)
	}

	after := loadServiceEntry(t, "P", service)
	if after == nil || !after.Credentials.isEmpty() {
		t.Fatalf("c: P's entry after the delete is %+v, want it kept without credentials", after)
	}

	if after.Sync.SyncIntervalHours != before.Sync.SyncIntervalHours || !after.Sync.LastSynced.Equal(before.Sync.LastSynced) {
		t.Errorf("c: P's sync data went from %+v to %+v, want it kept", before.Sync, after.Sync)
	}

	if err := DeleteServiceCredentials("P", service); !errors.Is(err, ErrServiceNotConnected) {
		t.Errorf("c: a second delete for P returned %v, want ErrServiceNotConnected", err)
	}

	if err := DeleteServiceCredentials("R", service); !errors.Is(err, ErrServiceNotConnected) {
		t.Errorf("c: a delete for R returned %v, want ErrServiceNotConnected", err)
	}
}
