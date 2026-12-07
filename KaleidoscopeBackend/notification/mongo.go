package notification

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var Collection *mongo.Collection

// EnsureIndexes creates the index a user's notifications are listed by, newest
// first with _id breaking ties (listNotifications), the index of a user's
// unread ones (countUnreadByType), an index by user, status and type
// (countActionNeeded, findLivePendingImageUpdates), and a partial index of the
// pending-update notifications still pending, by set (findPendingUpdateKeys).
// Idempotent, safe to call on every startup.
func EnsureIndexes(ctx context.Context) error {
	_, err := Collection.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}},
		{Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "read_at", Value: 1}}},
		{Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "status", Value: 1}, {Key: "type", Value: 1}}},
		{
			Keys:    bson.D{{Key: "payload.set_id", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{"type": TypePendingImageUpdate, "status": StatusPending}),
		},
	})
	return err
}

// notificationFilter narrows a user's notifications; an empty list or a nil
// read matches every value.
type notificationFilter struct {
	types    []Type
	statuses []Status
	read     *bool
}

// buildQuery returns the query for userID's notifications that f matches.
// Unread is matched as a null read_at: nothing stores a null, and the unread
// index serves it.
func (f notificationFilter) buildQuery(userID string) bson.M {

	query := bson.M{"user_id": userID}

	if len(f.types) > 0 {
		query["type"] = bson.M{"$in": f.types}
	}

	if len(f.statuses) > 0 {
		query["status"] = bson.M{"$in": f.statuses}
	}

	if f.read != nil {

		if *f.read {
			query["read_at"] = bson.M{"$ne": nil}
		} else {
			query["read_at"] = nil
		}
	}
	return query
}

// errUnknownCursor is returned for a cursor that isn't one of the user's
// notifications.
var errUnknownCursor = errors.New("unknown cursor")

// listQuery selects one page of a user's notifications.
type listQuery struct {
	filter notificationFilter
	after  bson.ObjectID //the previous page's next cursor; zero for the first page
	limit  int
}

// notificationPage is one page of a user's notifications, newest first.
type notificationPage struct {
	Notifications []Notification `json:"notifications"`
	NextCursor    string         `json:"next_cursor,omitempty"` //absent on the last page
}

// listNotifications returns userID's notifications that q matches, newest
// first (created_at, then _id), at most q.limit of them after q.after;
// q.limit must be positive. A notification that doesn't decode is logged and
// left out, but still counts toward the page and can be its next cursor, so
// paging passes it.
func listNotifications(ctx context.Context, userID string, q listQuery) (notificationPage, error) {

	query := q.filter.buildQuery(userID)

	if !q.after.IsZero() {

		var cursor struct {
			CreatedAt time.Time `bson:"created_at"`
		}
		err := Collection.FindOne(ctx, bson.M{"_id": q.after, "user_id": userID}, options.FindOne().SetProjection(bson.M{"created_at": 1})).Decode(&cursor)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return notificationPage{}, fmt.Errorf("%w: %s", errUnknownCursor, q.after.Hex())
		}

		if err != nil {
			return notificationPage{}, fmt.Errorf("reading the cursor notification: %w", err)
		}

		query["$or"] = bson.A{
			bson.M{"created_at": bson.M{"$lt": cursor.CreatedAt}},
			bson.M{"created_at": cursor.CreatedAt, "_id": bson.M{"$lt": q.after}},
		}
	}

	opts := options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}, {Key: "_id", Value: -1}}).SetLimit(int64(q.limit + 1))
	found, err := Collection.Find(ctx, query, opts)
	if err != nil {
		return notificationPage{}, fmt.Errorf("finding notifications: %w", err)
	}
	defer found.Close(ctx)

	page := notificationPage{Notifications: []Notification{}}
	var last bson.ObjectID
	for fetched := 0; found.Next(ctx); fetched++ {

		if fetched == q.limit {
			page.NextCursor = last.Hex()
			break
		}

		last, _ = found.Current.Lookup("_id").ObjectIDOK()
		var n Notification
		if err := found.Decode(&n); err != nil {
			log.Printf("------ Warning: notification %s left out of the list: %s ------", last.Hex(), err)
			continue
		}
		page.Notifications = append(page.Notifications, n)
	}

	if err := found.Err(); err != nil {
		return notificationPage{}, fmt.Errorf("reading notifications: %w", err)
	}
	return page, nil
}

// checkPending marks invalid the page's pending notifications that can no
// longer be acted on: superseded ones (findSupersededPendingUpdates) and those
// Validator rejects. The page shows the result. A failed check is logged, and
// what the other found is still written.
func (p *notificationPage) checkPending(ctx context.Context, userID string) {

	var pending []Notification
	for _, n := range p.Notifications {

		if n.Status == StatusPending {
			pending = append(pending, n)
		}
	}

	if len(pending) == 0 {
		return
	}

	invalid, err := findSupersededPendingUpdates(ctx, userID, pending)
	if err != nil {
		log.Printf("------ Warning: looking for newer pending updates of user [%s]: %s ------", userID, err)
	}

	if Validator != nil {

		rejected, err := Validator.FindInvalidNotifications(ctx, userID, pending)
		if err != nil {
			log.Printf("------ Warning: checking user [%s]'s pending notifications: %s ------", userID, err)
		}
		invalid = append(invalid, rejected...)
	}

	var stale []*Notification
	for i := range p.Notifications {

		if slices.Contains(invalid, p.Notifications[i].ID) {
			stale = append(stale, &p.Notifications[i])
		}
	}

	if err := invalidateNotifications(ctx, stale, time.Now().UTC().Truncate(time.Millisecond)); err != nil {
		log.Printf("------ Warning: invalidating user [%s]'s notifications: %s ------", userID, err)
	}
}

// countUnreadByType returns how many of userID's notifications are unread and
// not invalid, per known type, with every known type included. Unknown types
// aren't counted, matching the list.
func countUnreadByType(ctx context.Context, userID string) (map[Type]int64, error) {

	unread := false
	match := notificationFilter{read: &unread}.buildQuery(userID)
	match["status"] = bson.M{"$ne": StatusInvalid}

	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$group", Value: bson.M{"_id": "$type", "count": bson.M{"$sum": 1}}}},
	}
	grouped, err := Collection.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("counting unread notifications: %w", err)
	}

	var rows []struct {
		Type  Type  `bson:"_id"`
		Count int64 `bson:"count"`
	}
	if err := grouped.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("reading unread notification counts: %w", err)
	}

	counts := make(map[Type]int64, len(knownTypes))
	for _, typ := range knownTypes {
		counts[typ] = 0
	}

	for _, row := range rows {

		if _, known := counts[row.Type]; known {
			counts[row.Type] = row.Count
		}
	}
	return counts, nil
}

// countActionNeeded returns how many of userID's notifications of a known type
// are pending, read or not.
func countActionNeeded(ctx context.Context, userID string) (int64, error) {

	pending := notificationFilter{types: knownTypes, statuses: []Status{StatusPending}}
	count, err := Collection.CountDocuments(ctx, pending.buildQuery(userID))
	if err != nil {
		return 0, fmt.Errorf("counting notifications that need action: %w", err)
	}
	return count, nil
}

// markRead sets read_at to now on each of ids that is userID's and still
// unread, and returns every one of ids that is userID's, read before or not.
// The others are logged and left out. ids must not repeat: a match count equal
// to len(ids) is what skips looking up which ones matched.
func markRead(ctx context.Context, userID string, ids []bson.ObjectID, now time.Time) ([]bson.ObjectID, error) {

	owned := bson.M{"_id": bson.M{"$in": ids}, "user_id": userID}
	keepFirstRead := bson.A{bson.M{"$set": bson.M{"read_at": bson.M{"$ifNull": bson.A{"$read_at", now}}}}}
	result, err := Collection.UpdateMany(ctx, owned, keepFirstRead)
	if err != nil {
		return nil, fmt.Errorf("marking notifications read: %w", err)
	}

	if result.MatchedCount == int64(len(ids)) {
		return ids, nil
	}

	found, err := Collection.Find(ctx, owned, options.Find().SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return nil, fmt.Errorf("finding the notifications marked read: %w", err)
	}

	var matched []struct {
		ID bson.ObjectID `bson:"_id"`
	}
	if err := found.All(ctx, &matched); err != nil {
		return nil, fmt.Errorf("reading the notifications marked read: %w", err)
	}

	isOwned := make(map[bson.ObjectID]bool, len(matched))
	for _, n := range matched {
		isOwned[n.ID] = true
	}

	read := make([]bson.ObjectID, 0, len(matched))
	var others []string
	for _, id := range ids {

		if isOwned[id] {
			read = append(read, id)
		} else {
			others = append(others, id.Hex())
		}
	}

	log.Printf("------ Warning: user [%s] marked read notifications that aren't theirs, left out: %s ------", userID, strings.Join(others, ", "))
	return read, nil
}

// ValidityChecker judges pending notifications against state outside this
// package.
type ValidityChecker interface {
	// FindInvalidNotifications returns the IDs among pending, all in status
	// pending, that can no longer be acted on.
	FindInvalidNotifications(ctx context.Context, userID string, pending []Notification) ([]bson.ObjectID, error)
}

// Validator is set in main.go to imageset's check of the sets notifications
// name; nil checks nothing.
var Validator ValidityChecker

// findPendingUpdateKeys returns the keys of the pending-update notifications
// still pending for setIDs.
func findPendingUpdateKeys(ctx context.Context, setIDs []bson.ObjectID) ([]PendingUpdateKey, error) {

	if len(setIDs) == 0 {
		return nil, nil
	}

	filter := bson.M{"type": TypePendingImageUpdate, "status": StatusPending, "payload.set_id": bson.M{"$in": setIDs}}
	projection := bson.M{"payload.set_id": 1, "payload.service": 1, "payload.source_id": 1}
	cursor, err := Collection.Find(ctx, filter, options.Find().SetProjection(projection))
	if err != nil {
		return nil, fmt.Errorf("finding pending image update notifications: %w", err)
	}

	var stored []struct {
		Payload PendingUpdateKey `bson:"payload"`
	}
	if err := cursor.All(ctx, &stored); err != nil {
		return nil, fmt.Errorf("reading pending image update notifications: %w", err)
	}

	keys := make([]PendingUpdateKey, len(stored))
	for i, n := range stored {
		keys[i] = n.Payload
	}
	return keys, nil
}

// livePendingUpdateStatuses are the statuses a pending-update notification can
// still be settled from.
var livePendingUpdateStatuses = bson.M{"$in": []Status{StatusPending, StatusDeclined}}

// storedPendingImageUpdate is a stored pending-update notification, read back to
// be settled.
type storedPendingImageUpdate struct {
	ID        bson.ObjectID      `bson:"_id"`
	UserID    string             `bson:"user_id"`
	CreatedAt time.Time          `bson:"created_at"`
	ReadAt    time.Time          `bson:"read_at,omitempty"`
	Status    Status             `bson:"status"`
	Payload   PendingImageUpdate `bson:"payload"`
}

// findLivePendingImageUpdates returns userID's pending-update notifications
// still pending or declined under any of keys.
func findLivePendingImageUpdates(ctx context.Context, userID string, keys []PendingUpdateKey) ([]storedPendingImageUpdate, error) {

	if len(keys) == 0 {
		return nil, nil
	}

	matchKeys := make(bson.A, len(keys))
	for i, key := range keys {
		matchKeys[i] = bson.M{"payload.set_id": key.SetID, "payload.service": key.Service, "payload.source_id": key.SourceID}
	}

	filter := bson.M{"user_id": userID, "type": TypePendingImageUpdate, "status": livePendingUpdateStatuses, "$or": matchKeys}
	cursor, err := Collection.Find(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("finding live pending image update notifications: %w", err)
	}

	var live []storedPendingImageUpdate
	if err := cursor.All(ctx, &live); err != nil {
		return nil, fmt.Errorf("reading live pending image update notifications: %w", err)
	}
	return live, nil
}

// findSupersededPendingUpdates returns the pending updates among pending that a
// newer pending one for the same key supersedes, newer by created_at, then _id
// (the list's order). The newer one may be on another page.
func findSupersededPendingUpdates(ctx context.Context, userID string, pending []Notification) ([]bson.ObjectID, error) {

	var keys []PendingUpdateKey
	for _, n := range pending {

		if update, ok := n.Payload.(PendingImageUpdate); ok {
			keys = append(keys, update.PendingUpdateKey)
		}
	}

	live, err := findLivePendingImageUpdates(ctx, userID, keys)
	if err != nil {
		return nil, err
	}

	newest := make(map[PendingUpdateKey]storedPendingImageUpdate, len(live))
	for _, n := range live {

		if n.Status != StatusPending {
			continue
		}

		latest, seen := newest[n.Payload.PendingUpdateKey]
		if !seen || n.CreatedAt.After(latest.CreatedAt) || (n.CreatedAt.Equal(latest.CreatedAt) && bytes.Compare(n.ID[:], latest.ID[:]) > 0) {
			newest[n.Payload.PendingUpdateKey] = n
		}
	}

	var superseded []bson.ObjectID
	for _, n := range pending {

		update, ok := n.Payload.(PendingImageUpdate)
		if !ok {
			continue
		}

		if latest, found := newest[update.PendingUpdateKey]; found && latest.ID != n.ID {
			superseded = append(superseded, n.ID)
		}
	}
	return superseded, nil
}

// invalidateNotifications marks stale invalid in one write, each only while it's
// still pending with the updated_at it was read with, and updates the ones that
// landed in place; one changed since, or every one when it fails, is left as
// read.
func invalidateNotifications(ctx context.Context, stale []*Notification, now time.Time) error {

	//MongoDB rejects an empty $or
	if len(stale) == 0 {
		return nil
	}

	unchanged := make(bson.A, len(stale))
	ids := make([]bson.ObjectID, len(stale))
	for i, n := range stale {
		unchanged[i] = bson.M{"_id": n.ID, "user_id": n.UserID, "updated_at": n.UpdatedAt}
		ids[i] = n.ID
	}

	filter := bson.M{"status": StatusPending, "$or": unchanged}
	result, err := Collection.UpdateMany(ctx, filter, bson.M{"$set": bson.M{"status": StatusInvalid, "updated_at": now}})
	if err != nil {
		return err
	}

	landed := make(map[bson.ObjectID]bool, len(stale))
	switch result.MatchedCount {
	case 0:
		return nil

	case int64(len(stale)):
		for _, id := range ids {
			landed[id] = true
		}

	default:
		invalidatedNow := bson.M{"_id": bson.M{"$in": ids}, "status": StatusInvalid, "updated_at": now}
		found, err := Collection.Find(ctx, invalidatedNow, options.Find().SetProjection(bson.M{"_id": 1}))
		if err != nil {
			return fmt.Errorf("finding the ones invalidated: %w", err)
		}

		var matched []struct {
			ID bson.ObjectID `bson:"_id"`
		}
		if err := found.All(ctx, &matched); err != nil {
			return fmt.Errorf("finding the ones invalidated: %w", err)
		}

		for _, m := range matched {
			landed[m.ID] = true
		}
	}

	for _, n := range stale {

		if landed[n.ID] {
			n.Status, n.UpdatedAt = StatusInvalid, now
		}
	}
	return nil
}

// settleOnePendingImageUpdate makes n follow its copy to sets: with none it's
// invalidated; otherwise it's retargeted to sets[0], unless its own set is among
// them, and every other set gets a copy keeping its status and dates. Writes
// only take n while it's still live, and a retarget that misses copies nothing.
func settleOnePendingImageUpdate(ctx context.Context, n storedPendingImageUpdate, sets []bson.ObjectID, now time.Time) error {

	stillLive := bson.M{"_id": n.ID, "user_id": n.UserID, "status": livePendingUpdateStatuses}
	if len(sets) == 0 {

		if _, err := Collection.UpdateOne(ctx, stillLive, bson.M{"$set": bson.M{"status": StatusInvalid, "updated_at": now}}); err != nil {
			return fmt.Errorf("invalidating notification %s: %w", n.ID.Hex(), err)
		}
		return nil
	}

	copyTo := sets
	if !slices.Contains(sets, n.Payload.SetID) {

		result, err := Collection.UpdateOne(ctx, stillLive, bson.M{"$set": bson.M{"payload.set_id": sets[0], "updated_at": now}})
		if err != nil {
			return fmt.Errorf("retargeting notification %s: %w", n.ID.Hex(), err)
		}

		if result.MatchedCount == 0 {
			return nil //resolved since it was read
		}
		copyTo = sets[1:]
	}

	var errs []error
	for _, setID := range copyTo {

		if setID == n.Payload.SetID {
			continue
		}

		payload := n.Payload
		payload.SetID = setID
		copied := newNotification(n.UserID, payload, now)
		copied.CreatedAt, copied.ReadAt, copied.Status = n.CreatedAt, n.ReadAt, n.Status
		if _, err := Collection.InsertOne(ctx, copied); err != nil {
			errs = append(errs, fmt.Errorf("copying notification %s to set %s: %w", n.ID.Hex(), setID.Hex(), err))
		}
	}
	return errors.Join(errs...)
}

// SettlePendingImageUpdates makes userID's pending-update notifications follow
// their copies after a merge. locations maps each origin, the key a notification
// is stored under, to the sets its copy is held on now; with several, the first
// takes a retarget (settleOnePendingImageUpdate). Every live notification is
// read before any is written, so one moved onto a key another origin leaves is
// never settled twice. A failure doesn't stop the rest.
func SettlePendingImageUpdates(ctx context.Context, userID string, locations map[PendingUpdateKey][]bson.ObjectID) error {

	live, err := findLivePendingImageUpdates(ctx, userID, slices.Collect(maps.Keys(locations)))
	if err != nil {
		return err
	}

	now := time.Now()
	var errs []error
	for _, n := range live {
		if err := settleOnePendingImageUpdate(ctx, n, locations[n.Payload.PendingUpdateKey], now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// InvalidatePendingImageUpdates invalidates userID's pending-update
// notifications still pending for service; accepted and declined ones keep
// their status.
func InvalidatePendingImageUpdates(ctx context.Context, userID, service string) error {

	stillPending := bson.M{"user_id": userID, "type": TypePendingImageUpdate, "status": StatusPending, "payload.service": service}
	if _, err := Collection.UpdateMany(ctx, stillPending, bson.M{"$set": bson.M{"status": StatusInvalid, "updated_at": time.Now()}}); err != nil {
		return fmt.Errorf("invalidating pending %s image updates: %w", service, err)
	}
	return nil
}

// UserPendingImageUpdate is a pending-update payload and the user it's
// published for.
type UserPendingImageUpdate struct {
	UserID string
	Update PendingImageUpdate
}

// PublishUnmatchedPendingImageUpdates publishes each of wanted whose key has no
// notification still pending, and returns how many it published. A failed
// publish is logged and left for the next call; a failed lookup publishes
// nothing.
func PublishUnmatchedPendingImageUpdates(ctx context.Context, wanted []UserPendingImageUpdate) (int, error) {

	setIDs := make([]bson.ObjectID, len(wanted))
	for i, w := range wanted {
		setIDs[i] = w.Update.SetID
	}

	keys, err := findPendingUpdateKeys(ctx, setIDs)
	if err != nil {
		return 0, err
	}

	notified := make(map[PendingUpdateKey]bool, len(keys))
	for _, key := range keys {
		notified[key] = true
	}

	published := 0
	for _, w := range wanted {

		key := w.Update.PendingUpdateKey
		if notified[key] {
			continue
		}

		if err := Publish(w.UserID, w.Update); err != nil {
			log.Printf("------ Warning: publishing the missing pending update for %s/%s in set %s: %s ------", key.Service, key.SourceID, key.SetID.Hex(), err)
			continue
		}
		published++
	}
	return published, nil
}

// Publish stores p as a new notification for userID.
func Publish(userID string, p Payload) error {
	n := newNotification(userID, p, time.Now())
	if _, err := Collection.InsertOne(context.Background(), n); err != nil {
		return fmt.Errorf("storing %s notification: %w", n.Type, err)
	}
	return nil
}
