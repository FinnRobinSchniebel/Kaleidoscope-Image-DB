package services

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// this file is for interactions with the database. Not all database related access may be here but the ones that are pure database accessing functions should be placed in this file.

var ServicesDb *mongo.Collection

// RegistrationsDb holds one registrationEvent per finished connect or disconnect.
var RegistrationsDb *mongo.Collection

type ExternalApiSync struct {
	SyncIntervalHours int64     `json:"sync_interval_hours,omitempty" bson:"sync_interval_hours,omitempty"` // 0 = no schedule
	LastSynced        time.Time `json:"last_synced,omitempty"         bson:"last_synced,omitempty"`
}

type ExternalApiKeys struct {
	Key1     string `json:"key1,omitempty"     bson:"key1,omitempty"     form:"apiKey1"`
	Key2     string `json:"key2,omitempty"     bson:"key2,omitempty"     form:"apiKey2"`
	UserName string `json:"username,omitempty" bson:"username,omitempty" form:"username"`
	Password string `json:"password,omitempty" bson:"password,omitempty" form:"password"`
}

// credentialFields are ExternalApiKeys' bson names; a service counts as
// connected when at least one of them is set.
var credentialFields = []string{"key1", "key2", "username", "password"}

// isEmpty reports whether no credential field is set: the service isn't connected.
func (k ExternalApiKeys) isEmpty() bool {
	return k == ExternalApiKeys{}
}

// connectedFilter matches a services document whose serviceName entry has at
// least one credential field set.
func connectedFilter(serviceName string) bson.M {

	clauses := make(bson.A, 0, len(credentialFields))
	for _, field := range credentialFields {
		path := "services." + serviceName + ".credentials." + field
		clauses = append(clauses, bson.M{path: bson.M{"$nin": bson.A{nil, ""}}})
	}
	return bson.M{"$or": clauses}
}

// ServiceEntry groups one service's credentials and sync scheduling metadata
// as sub-documents under the service's key in UserServices.Services.
type ServiceEntry struct {
	Credentials ExternalApiKeys `bson:"credentials"`
	Sync        ExternalApiSync `bson:"sync"`
}

// One document per user; each service name is a key inside the Services map.
type UserServices struct {
	UserId   string                  `bson:"user_id"`
	Services map[string]ServiceEntry `bson:"services"`
}

// registrationEvent records a finished registration change: from At on, the
// user was Connected to Service or not. It's written once the change's hook
// has run; only the latest per user and service is read.
type registrationEvent struct {
	UserId    string    `bson:"user_id"`
	Service   string    `bson:"service"`
	Connected bool      `bson:"connected"`
	At        time.Time `bson:"at"`
}

// EnsureIndexes creates the index findLatestRegistrations sorts by, and the
// unique user_id index that keeps one services document per user. Idempotent,
// safe to call on every startup.
func EnsureIndexes(ctx context.Context) error {

	_, err := RegistrationsDb.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "service", Value: 1}, {Key: "user_id", Value: 1}, {Key: "at", Value: -1}, {Key: "_id", Value: -1}},
	})
	if err != nil {
		return fmt.Errorf("creating the registration history index: %w", err)
	}

	_, err = ServicesDb.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "user_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	if err != nil {
		return fmt.Errorf("creating the services user_id index: %w", err)
	}
	return nil
}

// recordRegistration appends an event saying whether userId is now connected
// to serviceName.
func recordRegistration(userId, serviceName string, connected bool) error {

	event := registrationEvent{UserId: userId, Service: serviceName, Connected: connected, At: time.Now()}
	if _, err := RegistrationsDb.InsertOne(context.Background(), event); err != nil {
		return fmt.Errorf("recording %s registration for user %s: %w", serviceName, userId, err)
	}
	return nil
}

// findLatestRegistrations returns each user's latest event for serviceName,
// keyed by user ID. Of two events at the same time, the later insert wins.
func findLatestRegistrations(serviceName string) (map[string]registrationEvent, error) {

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"service": serviceName}}},
		{{Key: "$sort", Value: bson.D{{Key: "user_id", Value: 1}, {Key: "at", Value: -1}, {Key: "_id", Value: -1}}}},
		{{Key: "$group", Value: bson.M{"_id": "$user_id", "latest": bson.M{"$first": "$$ROOT"}}}},
		{{Key: "$replaceRoot", Value: bson.M{"newRoot": "$latest"}}},
	}

	cursor, err := RegistrationsDb.Aggregate(context.Background(), pipeline)
	if err != nil {
		return nil, fmt.Errorf("reading %s registrations: %w", serviceName, err)
	}
	defer cursor.Close(context.Background())

	var events []registrationEvent
	if err := cursor.All(context.Background(), &events); err != nil {
		return nil, fmt.Errorf("reading %s registrations: %w", serviceName, err)
	}

	latest := make(map[string]registrationEvent, len(events))
	for _, event := range events {
		latest[event.UserId] = event
	}
	return latest, nil
}

// AddServiceCredentials upserts credentials for a single service into the user's services document.
// If the user has no services document yet, one is created. Sync scheduling metadata
// (services.<name>.sync) is left untouched.
func AddServiceCredentials(userId string, serviceName string, creds ExternalApiKeys) error {

	filter := bson.M{"user_id": userId}
	update := bson.M{
		"$set": bson.M{
			"services." + serviceName + ".credentials": creds,
		},
	}
	_, err := ServicesDb.UpdateOne(context.Background(), filter, update, options.UpdateOne().SetUpsert(true))
	if err != nil {
		fmt.Printf("ERROR: Failed to add service credentials for user: %s, for service: %s", userId, serviceName)
	} else {
		fmt.Printf("User: %s, Added service: %s", userId, serviceName)
	}
	return err
}

// SetServiceSyncInterval upserts a service's sync interval into the user's
// services document, leaving LastSynced and stored credentials untouched.
func SetServiceSyncInterval(userId string, serviceName string, hours int64) error {
	filter := bson.M{"user_id": userId}
	update := bson.M{
		"$set": bson.M{
			"services." + serviceName + ".sync.sync_interval_hours": hours,
		},
	}
	_, err := ServicesDb.UpdateOne(context.Background(), filter, update, options.UpdateOne().SetUpsert(true))
	return err
}

// SetServiceLastSynced records when a service's periodic sync last started for
// a user, leaving SyncIntervalHours and stored credentials untouched.
func SetServiceLastSynced(userId string, serviceName string, when time.Time) error {
	filter := bson.M{"user_id": userId}
	update := bson.M{
		"$set": bson.M{
			"services." + serviceName + ".sync.last_synced": when,
		},
	}
	_, err := ServicesDb.UpdateOne(context.Background(), filter, update, options.UpdateOne().SetUpsert(true))
	return err
}

// clearServiceLastSynced removes serviceName's last_synced from the user's
// services document, keeping the interval. A missing entry stays missing.
func clearServiceLastSynced(userId, serviceName string) error {

	update := bson.M{"$unset": bson.M{"services." + serviceName + ".sync.last_synced": ""}}
	if _, err := ServicesDb.UpdateOne(context.Background(), bson.M{"user_id": userId}, update); err != nil {
		return fmt.Errorf("clearing %s last synced for user %s: %w", serviceName, userId, err)
	}
	return nil
}

// GetAllUsersWithService returns the services document of every user connected
// to serviceName (connectedFilter). Used at startup to restore periodic schedules.
func GetAllUsersWithService(serviceName string) ([]UserServices, error) {
	cursor, err := ServicesDb.Find(context.Background(), connectedFilter(serviceName))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var docs []UserServices
	if err := cursor.All(context.Background(), &docs); err != nil {
		return nil, err
	}
	return docs, nil
}

// GetServiceEntry returns the stored credentials+sync document for a single service.
func GetServiceEntry(userId string, serviceName string) (*ServiceEntry, error) {
	filter := bson.M{"user_id": userId}
	var doc UserServices
	if err := ServicesDb.FindOne(context.Background(), filter).Decode(&doc); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, fmt.Errorf("%w: %q", ErrServiceNotConnected, serviceName)
		}
		return nil, err
	}
	entry, ok := doc.Services[serviceName]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrServiceNotConnected, serviceName)
	}
	return &entry, nil
}

// GetServiceCredentials returns the stored credentials for a single service,
// or ErrServiceNotConnected when none are set.
func GetServiceCredentials(userId string, serviceName string) (*ExternalApiKeys, error) {
	entry, err := GetServiceEntry(userId, serviceName)
	if err != nil {
		return nil, err
	}

	if entry.Credentials.isEmpty() {
		return nil, fmt.Errorf("%w: %q", ErrServiceNotConnected, serviceName)
	}
	return &entry.Credentials, nil
}

// GetServiceSync returns the stored sync scheduling metadata for a single service.
func GetServiceSync(userId string, serviceName string) (*ExternalApiSync, error) {
	entry, err := GetServiceEntry(userId, serviceName)
	if err != nil {
		return nil, err
	}
	return &entry.Sync, nil
}

// DeleteServiceCredentials removes serviceName's credentials from the user's
// services document, keeping its sync data. ErrServiceNotConnected when none
// are stored.
func DeleteServiceCredentials(userId string, serviceName string) error {

	filter := connectedFilter(serviceName)
	filter["user_id"] = userId
	update := bson.M{"$unset": bson.M{"services." + serviceName + ".credentials": ""}}

	result, err := ServicesDb.UpdateOne(context.Background(), filter, update)
	if err != nil {
		return err
	}

	if result.MatchedCount == 0 {
		return fmt.Errorf("%w: %q", ErrServiceNotConnected, serviceName)
	}
	return nil
}
