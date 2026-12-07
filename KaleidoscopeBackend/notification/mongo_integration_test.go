//go:build integration

package notification

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/testdb"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// useNotificationsTestDatabase points Collection at a fresh test database with
// the real indexes, reached with opts, until the test ends.
func useNotificationsTestDatabase(t *testing.T, opts ...*options.ClientOptions) {

	t.Helper()
	db := testdb.CreateDatabase(t, opts...)
	old := Collection
	Collection = db.Collection("notifications")
	t.Cleanup(func() { Collection = old })

	if err := EnsureIndexes(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// storeNotification inserts n as given and returns its ID.
func storeNotification(t *testing.T, n Notification) bson.ObjectID {

	t.Helper()
	result, err := Collection.InsertOne(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return result.InsertedID.(bson.ObjectID)
}

// fakeValidator is a ValidityChecker that answers with find.
type fakeValidator struct {
	find func(pending []Notification) ([]bson.ObjectID, error)
}

func (v fakeValidator) FindInvalidNotifications(_ context.Context, _ string, pending []Notification) ([]bson.ObjectID, error) {
	return v.find(pending)
}

func TestSettlePendingImageUpdates(t *testing.T) {

	db := testdb.CreateDatabase(t)
	old := Collection
	Collection = db.Collection("notifications")
	t.Cleanup(func() { Collection = old })

	ctx := context.Background()
	published, read := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	key := func(setID bson.ObjectID) PendingUpdateKey {
		return PendingUpdateKey{SetID: setID, Service: "pixiv", SourceID: "7"}
	}

	//a notification as published at a fixed past time, read at readAt unless it's zero
	store := func(user string, setID bson.ObjectID, status Status, readAt time.Time) bson.ObjectID {

		t.Helper()
		n := newNotification(user, PendingImageUpdate{PendingUpdateKey: key(setID)}, published)
		n.Status, n.ReadAt = status, readAt
		result, err := Collection.InsertOne(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		return result.InsertedID.(bson.ObjectID)
	}

	load := func(id bson.ObjectID) storedPendingImageUpdate {

		t.Helper()
		var n storedPendingImageUpdate
		if err := Collection.FindOne(ctx, bson.M{"_id": id}).Decode(&n); err != nil {
			t.Fatalf("loading notification %s: %v", id.Hex(), err)
		}
		return n
	}

	copiesOn := func(setID bson.ObjectID) []storedPendingImageUpdate {

		t.Helper()
		cursor, err := Collection.Find(ctx, bson.M{"payload.set_id": setID})
		if err != nil {
			t.Fatal(err)
		}

		var found []storedPendingImageUpdate
		if err := cursor.All(ctx, &found); err != nil {
			t.Fatal(err)
		}
		return found
	}

	//each origin's other sets are made before its own, so the sorted first one is never its own
	s2, s3a, s3b, s4b, s5a, s5b, s6 := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	o1, o2, o3, o4, o5, o6, o7 := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()

	n1 := store("user1", o1, StatusPending, time.Time{})
	n1Accepted := store("user1", o1, StatusAccepted, time.Time{})
	n1OtherUser := store("user2", o1, StatusPending, time.Time{})
	n2 := store("user1", o2, StatusPending, read)
	n3 := store("user1", o3, StatusPending, time.Time{})
	n4 := store("user1", o4, StatusPending, time.Time{})
	n4Accepted := store("user1", o4, StatusAccepted, time.Time{})
	n5 := store("user1", o5, StatusDeclined, time.Time{})
	n7 := store("user1", o7, StatusPending, time.Time{})

	locations := map[PendingUpdateKey][]bson.ObjectID{
		key(o1): nil,
		key(o2): {s2},
		key(o3): {s3a, s3b},
		key(o4): {s4b, o4},
		key(o5): {s5a, s5b},
		key(o6): {s6},
	}

	//each pair moves one origin onto the set the other leaves; a settle that doesn't read first fails some
	type pair struct{ moved, left, movedOnto bson.ObjectID }
	pairs := make([]pair, 10)
	for i := range pairs {

		from, onto := bson.NewObjectID(), bson.NewObjectID()
		pairs[i] = pair{moved: store("user1", from, StatusPending, time.Time{}), left: store("user1", onto, StatusPending, time.Time{}), movedOnto: onto}
		locations[key(from)], locations[key(onto)] = []bson.ObjectID{onto}, nil
	}

	if err := SettlePendingImageUpdates(ctx, "user1", locations); err != nil {
		t.Fatal(err)
	}

	if got := load(n1); got.Status != StatusInvalid || got.Payload.SetID != o1 {
		t.Errorf("O1 with no location: %+v, want it invalid", got)
	}

	if got := load(n1Accepted); got.Status != StatusAccepted || got.Payload.SetID != o1 {
		t.Errorf("O1's accepted one: %+v, want it untouched", got)
	}

	if got := load(n1OtherUser); got.Status != StatusPending || got.Payload.SetID != o1 {
		t.Errorf("user2's under O1's key: %+v, want it untouched", got)
	}

	if got := load(n7); got.Status != StatusPending || got.Payload.SetID != o7 {
		t.Errorf("O7, not being settled: %+v, want it untouched", got)
	}

	if got := load(n2); got.Status != StatusPending || got.Payload.SetID != s2 || !got.CreatedAt.Equal(published) || !got.ReadAt.Equal(read) {
		t.Errorf("O2 with one location: %+v, want it pending on S2 with its CreatedAt and ReadAt", got)
	}

	if got := load(n3); got.Status != StatusPending || got.Payload.SetID != s3a {
		t.Errorf("O3: %+v, want it retargeted to S3a", got)
	}

	if got := copiesOn(s3b); len(got) != 1 || got[0].ID == n3 || got[0].Status != StatusPending || !got[0].CreatedAt.Equal(published) || got[0].Payload.SourceID != "7" {
		t.Errorf("O3's copy on S3b: %+v, want one pending copy with O3's CreatedAt", got)
	}

	if got := load(n4); got.Status != StatusPending || got.Payload.SetID != o4 {
		t.Errorf("O4 among its own locations: %+v, want it left in place", got)
	}

	//a resolved one is never copied
	if got := copiesOn(s4b); len(got) != 1 || got[0].Status != StatusPending {
		t.Errorf("O4's copy on S4b: %+v, want one pending copy", got)
	}

	if got := load(n4Accepted); got.Status != StatusAccepted || got.Payload.SetID != o4 {
		t.Errorf("O4's accepted one: %+v, want it untouched", got)
	}

	if got := load(n5); got.Status != StatusDeclined || got.Payload.SetID != s5a {
		t.Errorf("O5: %+v, want it retargeted to S5a, still declined", got)
	}

	if got := copiesOn(s5b); len(got) != 1 || got[0].Status != StatusDeclined {
		t.Errorf("O5's copy on S5b: %+v, want one declined copy", got)
	}

	if got := copiesOn(s6); len(got) != 0 {
		t.Errorf("O6 with no notification: %+v on S6, want nothing written", got)
	}

	for i, p := range pairs {

		if got := load(p.left); got.Status != StatusInvalid || got.Payload.SetID != p.movedOnto {
			t.Errorf("pair %d: the origin left with no location %+v, want it invalid in place", i, got)
		}

		if got := load(p.moved); got.Status != StatusPending || got.Payload.SetID != p.movedOnto {
			t.Errorf("pair %d: the moved origin %+v, want it pending on %s", i, got, p.movedOnto.Hex())
		}
	}
}

func TestListNotifications(t *testing.T) {

	useNotificationsTestDatabase(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 1, 9, 0, 0, 123000000, time.UTC)
	minute := func(m float64) time.Time { return base.Add(time.Duration(m * float64(time.Minute))) }

	//a notification of typ stored under id; a type that isn't known gets an import report's payload
	add := func(id bson.ObjectID, user string, created time.Time, typ Type, status Status, read bool) {

		t.Helper()
		var payload Payload = &ImportReport{Origin: "zip"}
		switch typ {
		case TypeSuggestedMerge:
			payload = SuggestedMerge{SetID: bson.NewObjectID()}
		case TypePendingImageUpdate:
			payload = PendingImageUpdate{PendingUpdateKey{SetID: bson.NewObjectID(), Service: "pixiv", SourceID: "7"}}
		}

		n := newNotification(user, payload, created)
		n.ID, n.Type, n.Status, n.ReadAt = id, typ, status, time.Time{}
		if read {
			n.ReadAt = created.Add(time.Hour)
		}
		storeNotification(t, n)
	}

	//made in this order so p3 > p4 and p9 > p10, which orders each tied pair
	p1, p2, p4, p3, p5, p6 := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	p7, p8, p10, p9, p11 := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	q1, q2 := bson.NewObjectID(), bson.NewObjectID()

	add(p1, "user1", minute(11), TypeImportReport, "", false)
	add(p2, "user1", minute(10), TypePendingImageUpdate, StatusPending, false)
	add(p3, "user1", minute(9), TypeSuggestedMerge, StatusPending, false)
	add(p4, "user1", minute(9), TypeSuggestedMerge, StatusDeclined, true)
	add(p5, "user1", minute(8), TypeImportReport, "", true)
	add(p6, "user1", minute(7), "bogus", "", false)
	add(p7, "user1", minute(6), TypePendingImageUpdate, StatusInvalid, false)
	add(p8, "user1", minute(5), TypeImportReport, "", false)
	add(p9, "user1", minute(4), TypePendingImageUpdate, StatusDeclined, true)
	add(p10, "user1", minute(4), TypeSuggestedMerge, StatusCombined, true)
	add(p11, "user1", minute(3), TypeImportReport, "", true)
	add(q1, "user2", minute(7.5), TypeImportReport, "", false)
	add(q2, "user2", minute(2), TypeSuggestedMerge, StatusPending, false)

	//the oldest of user1's, with an envelope field that doesn't decode; every case that matches it leaves it out
	badEnvelope := bson.M{"_id": bson.NewObjectID(), "user_id": "user1", "type": TypeSuggestedMerge, "created_at": minute(1),
		"updated_at": "yesterday", "status": StatusPending, "payload": bson.M{"set_id": bson.NewObjectID()}}
	if _, err := Collection.InsertOne(ctx, badEnvelope); err != nil {
		t.Fatal(err)
	}

	//every page of q for user, following next_cursor from q.after
	allPages := func(user string, q listQuery) []notificationPage {

		t.Helper()
		var pages []notificationPage
		for range 20 {

			page, err := listNotifications(ctx, user, q)
			if err != nil {
				t.Fatal(err)
			}

			pages = append(pages, page)
			if page.NextCursor == "" {
				return pages
			}

			if q.after, err = bson.ObjectIDFromHex(page.NextCursor); err != nil {
				t.Fatal(err)
			}
		}
		t.Fatal("paging didn't end")
		return nil
	}

	idsOf := func(pages []notificationPage) [][]bson.ObjectID {

		ids := make([][]bson.ObjectID, len(pages))
		for i, page := range pages {

			ids[i] = []bson.ObjectID{}
			for _, n := range page.Notifications {
				ids[i] = append(ids[i], n.ID)
			}
		}
		return ids
	}

	samePages := func(got, want [][]bson.ObjectID) bool {
		return slices.EqualFunc(got, want, func(a, b []bson.ObjectID) bool { return slices.Equal(a, b) })
	}

	unread, read := false, true
	decisions := []Type{TypeSuggestedMerge, TypePendingImageUpdate}

	pages := allPages("user1", listQuery{limit: 3})
	want := [][]bson.ObjectID{{p1, p2, p3}, {p4, p5}, {p7, p8, p9}, {p10, p11}}
	if got := idsOf(pages); !samePages(got, want) {
		t.Errorf("a. limit 3: pages %v, want %v", got, want)
	}

	if len(pages) > 1 && pages[1].NextCursor != p6.Hex() {
		t.Errorf("a. the second page's next cursor is %s, want the bogus notification %s", pages[1].NextCursor, p6.Hex())
	}

	pages = allPages("user1", listQuery{filter: notificationFilter{types: []Type{TypeImportReport}}, limit: 4})
	if got, want := idsOf(pages), [][]bson.ObjectID{{p1, p5, p8, p11}}; !samePages(got, want) {
		t.Errorf("b. a limit equal to the matches: pages %v, want %v with no next cursor", got, want)
	}

	if page, err := listNotifications(ctx, "user3", listQuery{limit: 3}); err != nil || page.Notifications == nil || len(page.Notifications) != 0 || page.NextCursor != "" {
		t.Errorf("c. a user with none: %+v (%v), want an empty, non-nil list and no cursor", page, err)
	}

	filtered := []struct {
		name string
		q    listQuery
		want [][]bson.ObjectID
	}{
		{"types", listQuery{filter: notificationFilter{types: decisions}, limit: 100}, [][]bson.ObjectID{{p2, p3, p4, p7, p9, p10}}},
		{"statuses", listQuery{filter: notificationFilter{statuses: []Status{StatusPending, StatusDeclined}}, limit: 100}, [][]bson.ObjectID{{p2, p3, p4, p9}}},
		{"unread", listQuery{filter: notificationFilter{read: &unread}, limit: 100}, [][]bson.ObjectID{{p1, p2, p3, p7, p8}}},
		{"read", listQuery{filter: notificationFilter{read: &read}, limit: 100}, [][]bson.ObjectID{{p4, p5, p9, p10, p11}}},
		{"unread decisions at limit 2", listQuery{filter: notificationFilter{types: decisions, read: &unread}, limit: 2}, [][]bson.ObjectID{{p2, p3}, {p7}}},
	}
	for _, tt := range filtered {

		if got := idsOf(allPages("user1", tt.q)); !samePages(got, tt.want) {
			t.Errorf("d. %s: pages %v, want %v", tt.name, got, tt.want)
		}
	}

	for _, cursor := range []bson.ObjectID{q1, bson.NewObjectID()} {

		if _, err := listNotifications(ctx, "user1", listQuery{after: cursor, limit: 3}); !errors.Is(err, errUnknownCursor) {
			t.Errorf("e. cursor %s: %v, want errUnknownCursor", cursor.Hex(), err)
		}
	}
}

func TestNotificationCounts(t *testing.T) {

	useNotificationsTestDatabase(t)
	ctx := context.Background()
	created := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

	//a notification of typ; a type that isn't known gets an import report's payload
	add := func(user string, typ Type, status Status, read bool) {

		t.Helper()
		var payload Payload = &ImportReport{Origin: "zip"}
		switch typ {
		case TypeSuggestedMerge:
			payload = SuggestedMerge{SetID: bson.NewObjectID()}
		case TypePendingImageUpdate:
			payload = PendingImageUpdate{PendingUpdateKey{SetID: bson.NewObjectID(), Service: "pixiv", SourceID: "7"}}
		}

		n := newNotification(user, payload, created)
		n.Type, n.Status, n.ReadAt = typ, status, time.Time{}
		if read {
			n.ReadAt = created
		}
		storeNotification(t, n)
	}

	add("user1", TypeImportReport, "", false)
	add("user1", TypeImportReport, "", false)
	add("user1", TypeImportReport, "", true)
	add("user1", TypeSuggestedMerge, StatusPending, false)
	add("user1", TypeSuggestedMerge, StatusPending, true)
	add("user1", TypeSuggestedMerge, StatusDeclined, false)
	add("user1", TypeSuggestedMerge, StatusInvalid, false)
	add("user1", TypeSuggestedMerge, StatusCombined, true)
	add("user1", TypeSuggestedMerge, StatusAccepted, true)
	add("user1", TypePendingImageUpdate, StatusInvalid, false)
	add("user1", TypePendingImageUpdate, StatusPending, true)
	add("user1", "bogus", "", false)
	add("user1", "bogus", StatusPending, false)
	add("user2", TypeImportReport, "", false)
	add("user2", TypePendingImageUpdate, StatusPending, false)

	want := map[Type]int64{TypeImportReport: 2, TypeSuggestedMerge: 2, TypePendingImageUpdate: 0}
	if got, err := countUnreadByType(ctx, "user1"); err != nil || !maps.Equal(got, want) {
		t.Errorf("user1's unread: %v (%v), want %v", got, err, want)
	}

	if got, err := countActionNeeded(ctx, "user1"); err != nil || got != 3 {
		t.Errorf("user1's action needed: %d (%v), want 3", got, err)
	}

	none := map[Type]int64{TypeImportReport: 0, TypeSuggestedMerge: 0, TypePendingImageUpdate: 0}
	if got, err := countUnreadByType(ctx, "user3"); err != nil || !maps.Equal(got, none) {
		t.Errorf("unread for a user with none: %v (%v), want %v", got, err, none)
	}

	if got, err := countActionNeeded(ctx, "user3"); err != nil || got != 0 {
		t.Errorf("action needed for a user with none: %d (%v), want 0", got, err)
	}
}

func TestMarkRead(t *testing.T) {

	useNotificationsTestDatabase(t)
	ctx := context.Background()
	created, firstRead := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	//a pending update for user, read at readAt unless it's zero
	add := func(user string, readAt time.Time) bson.ObjectID {

		t.Helper()
		n := newNotification(user, PendingImageUpdate{PendingUpdateKey{SetID: bson.NewObjectID(), Service: "pixiv", SourceID: "7"}}, created)
		n.ReadAt = readAt
		return storeNotification(t, n)
	}

	load := func(id bson.ObjectID) Notification {

		t.Helper()
		var n Notification
		if err := Collection.FindOne(ctx, bson.M{"_id": id}).Decode(&n); err != nil {
			t.Fatalf("loading notification %s: %v", id.Hex(), err)
		}
		return n
	}

	a, b := add("user1", time.Time{}), add("user1", firstRead)
	if read, err := markRead(ctx, "user1", []bson.ObjectID{a, b}, now); err != nil || !slices.Equal(read, []bson.ObjectID{a, b}) {
		t.Errorf("a. returned %v (%v), want A and B", read, err)
	}

	if got := load(a); !got.ReadAt.Equal(now) || !got.UpdatedAt.Equal(created) {
		t.Errorf("a. A: read at %v, updated at %v; want read at %v and its updated_at kept", got.ReadAt, got.UpdatedAt, now)
	}

	if got := load(b); !got.ReadAt.Equal(firstRead) || !got.UpdatedAt.Equal(created) {
		t.Errorf("a. B, already read: read at %v, updated at %v; want both kept", got.ReadAt, got.UpdatedAt)
	}

	c, d, missing := add("user1", time.Time{}), add("user2", time.Time{}), bson.NewObjectID()
	if read, err := markRead(ctx, "user1", []bson.ObjectID{c, d, missing}, now); err != nil || !slices.Equal(read, []bson.ObjectID{c}) {
		t.Errorf("b. returned %v (%v), want only C", read, err)
	}

	if got := load(c); !got.ReadAt.Equal(now) {
		t.Errorf("b. C: read at %v, want %v", got.ReadAt, now)
	}

	if got := load(d); !got.ReadAt.IsZero() {
		t.Errorf("b. user2's D was marked read at %v", got.ReadAt)
	}

	if read, err := markRead(ctx, "user1", []bson.ObjectID{d}, now); err != nil || read == nil || len(read) != 0 {
		t.Errorf("c. only user2's D: returned %v (%v), want an empty list", read, err)
	}

	if got := load(d); !got.ReadAt.IsZero() {
		t.Errorf("c. user2's D was marked read at %v", got.ReadAt)
	}
}

func TestCheckPendingNotifications(t *testing.T) {

	useNotificationsTestDatabase(t)
	ctx := context.Background()
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	oldValidator := Validator
	t.Cleanup(func() { Validator = oldValidator })

	//stores payload for user in status at base plus minutes, read or not; IDs grow in call order
	add := func(user string, payload Payload, status Status, minutes int, read bool) bson.ObjectID {

		t.Helper()
		created := base.Add(time.Duration(minutes) * time.Minute)
		n := newNotification(user, payload, created)
		n.ID, n.Status, n.ReadAt = bson.NewObjectID(), status, time.Time{}
		if read {
			n.ReadAt = created
		}
		return storeNotification(t, n)
	}

	newKey := func() PendingUpdateKey {
		return PendingUpdateKey{SetID: bson.NewObjectID(), Service: "pixiv", SourceID: "7"}
	}

	update := func(key PendingUpdateKey) Payload { return PendingImageUpdate{key} }
	suggestion := func() Payload { return SuggestedMerge{SetID: bson.NewObjectID()} }

	load := func(id bson.ObjectID) Notification {

		t.Helper()
		var n Notification
		if err := Collection.FindOne(ctx, bson.M{"_id": id}).Decode(&n); err != nil {
			t.Fatalf("loading notification %s: %v", id.Hex(), err)
		}
		return n
	}

	//all of user's notifications as one page, only the unread ones when unreadOnly
	listAll := func(user string, unreadOnly bool) notificationPage {

		t.Helper()
		q := listQuery{limit: 100}
		if unreadOnly {
			unread := false
			q.filter.read = &unread
		}

		page, err := listNotifications(ctx, user, q)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}

	idsOf := func(notifications []Notification) map[bson.ObjectID]bool {

		ids := make(map[bson.ObjectID]bool, len(notifications))
		for _, n := range notifications {
			ids[n.ID] = true
		}
		return ids
	}

	keyA, keyB, keyC, keyD, keyE, keyF := newKey(), newKey(), newKey(), newKey(), newKey(), newKey()
	oldA := add("user1", update(keyA), StatusPending, 1, false)
	newA := add("user1", update(keyA), StatusPending, 2, false)
	lowB := add("user1", update(keyB), StatusPending, 3, false)
	highB := add("user1", update(keyB), StatusPending, 3, false)
	pendC := add("user1", update(keyC), StatusPending, 4, false)
	declC := add("user1", update(keyC), StatusDeclined, 5, false)
	declD := add("user1", update(keyD), StatusDeclined, 6, false)
	pendD := add("user1", update(keyD), StatusPending, 7, false)
	unreadE := add("user1", update(keyE), StatusPending, 8, false)
	add("user1", update(keyE), StatusPending, 9, true)
	mineF := add("user1", update(keyF), StatusPending, 10, false)
	add("user2", update(keyF), StatusPending, 11, false)
	receipt := add("user1", &ImportReport{Origin: "zip"}, "", 12, false)
	declinedSugg := add("user1", suggestion(), StatusDeclined, 13, false)
	invalidSugg := add("user1", suggestion(), StatusInvalid, 14, false)
	sugg1 := add("user1", suggestion(), StatusPending, 15, false)
	sugg2 := add("user1", suggestion(), StatusPending, 16, false)
	moved := add("user1", suggestion(), StatusPending, 17, false)
	handDeclined := add("user1", suggestion(), StatusPending, 18, false)

	names := map[bson.ObjectID]string{
		oldA: "a. A's older", newA: "a. A's newer", lowB: "a. B's lower ID", highB: "a. B's higher ID",
		pendC: "a. C's pending, older than a declined one", declC: "a. C's declined", declD: "a. D's declined, older than a pending one",
		pendD: "a. D's pending", unreadE: "a. E's unread, older than a read one off the page", mineF: "a. F, older than user2's",
		receipt: "b. the receipt", declinedSugg: "b. the declined suggestion", invalidSugg: "b. the invalid suggestion",
		sugg1: "b. the rejected suggestion", sugg2: "b. the kept suggestion", moved: "c. the retargeted one", handDeclined: "c. the hand-declined one",
	}

	//read=false leaves E's newer, read one off the page
	page := listAll("user1", true)
	before := make(map[bson.ObjectID]Notification, len(page.Notifications))
	for _, n := range page.Notifications {
		before[n.ID] = n
	}

	if len(before) != len(names) {
		t.Fatalf("the page holds %d notifications, want %d", len(before), len(names))
	}

	//c. after the page was read: one retargeted (updated_at moved), one declined by hand (updated_at kept)
	retargeted := base.Add(time.Hour)
	if _, err := Collection.UpdateOne(ctx, bson.M{"_id": moved}, bson.M{"$set": bson.M{"updated_at": retargeted}}); err != nil {
		t.Fatal(err)
	}

	if _, err := Collection.UpdateOne(ctx, bson.M{"_id": handDeclined}, bson.M{"$set": bson.M{"status": StatusDeclined}}); err != nil {
		t.Fatal(err)
	}

	var given []Notification
	Validator = fakeValidator{find: func(pending []Notification) ([]bson.ObjectID, error) {
		given = pending
		return []bson.ObjectID{sugg1, moved, handDeclined}, nil
	}}
	page.checkPending(ctx, "user1")

	wantGiven := idsOf([]Notification{{ID: oldA}, {ID: newA}, {ID: lowB}, {ID: highB}, {ID: pendC}, {ID: pendD}, {ID: unreadE}, {ID: mineF},
		{ID: sugg1}, {ID: sugg2}, {ID: moved}, {ID: handDeclined}})
	if got := idsOf(given); !maps.Equal(got, wantGiven) {
		t.Errorf("b. the hook was given %d notifications, want the page's %d pending ones", len(got), len(wantGiven))
	}

	invalidated := []bson.ObjectID{oldA, lowB, unreadE, sugg1}
	for _, n := range page.Notifications {

		stored, was := load(n.ID), before[n.ID]
		switch {
		case slices.Contains(invalidated, n.ID):
			if stored.Status != StatusInvalid || n.Status != StatusInvalid || !stored.UpdatedAt.After(was.UpdatedAt) || !n.UpdatedAt.Equal(stored.UpdatedAt) || n.UpdatedAt.Location() != time.UTC {
				t.Errorf("%s: stored %q at %v, page %q at %v; want both invalid at the same later UTC time", names[n.ID], stored.Status, stored.UpdatedAt, n.Status, n.UpdatedAt)
			}

		case n.ID == moved:
			if stored.Status != StatusPending || !stored.UpdatedAt.Equal(retargeted) || n.Status != StatusPending {
				t.Errorf("%s: stored %q at %v, page %q; want it left alone", names[n.ID], stored.Status, stored.UpdatedAt, n.Status)
			}

		case n.ID == handDeclined:
			if stored.Status != StatusDeclined || !stored.UpdatedAt.Equal(was.UpdatedAt) || n.Status != StatusPending {
				t.Errorf("%s: stored %q, page %q; want it left alone", names[n.ID], stored.Status, n.Status)
			}

		default:
			if stored.Status != was.Status || !stored.UpdatedAt.Equal(was.UpdatedAt) || n.Status != was.Status || !n.UpdatedAt.Equal(was.UpdatedAt) {
				t.Errorf("%s changed: stored %q at %v, page %q at %v; want %q at %v", names[n.ID], stored.Status, stored.UpdatedAt, n.Status, n.UpdatedAt, was.Status, was.UpdatedAt)
			}
		}
	}

	//d. a failing hook still lets the superseded one be written
	keyH := newKey()
	oldH := add("user3", update(keyH), StatusPending, 1, false)
	newH := add("user3", update(keyH), StatusPending, 2, false)
	Validator = fakeValidator{find: func([]Notification) ([]bson.ObjectID, error) { return nil, errors.New("the set check failed") }}
	pageH := listAll("user3", false)
	pageH.checkPending(ctx, "user3")
	if load(oldH).Status != StatusInvalid || load(newH).Status != StatusPending {
		t.Errorf("d. a failing hook: H's older %q, newer %q; want invalid and pending", load(oldH).Status, load(newH).Status)
	}

	//d. with no hook, only the superseded rule runs
	keyI := newKey()
	oldI := add("user4", update(keyI), StatusPending, 1, false)
	add("user4", update(keyI), StatusPending, 2, false)
	sugg4 := add("user4", suggestion(), StatusPending, 3, false)
	Validator = nil
	pageI := listAll("user4", false)
	pageI.checkPending(ctx, "user4")
	if load(oldI).Status != StatusInvalid || load(sugg4).Status != StatusPending {
		t.Errorf("d. no hook: I's older %q, the suggestion %q; want invalid and pending", load(oldI).Status, load(sugg4).Status)
	}

	//e. nothing pending, nothing checked
	add("user5", &ImportReport{Origin: "zip"}, "", 1, false)
	add("user5", suggestion(), StatusDeclined, 2, false)
	Validator = fakeValidator{find: func([]Notification) ([]bson.ObjectID, error) {
		t.Error("e. the hook was called for a page with nothing pending")
		return nil, nil
	}}
	pageE := listAll("user5", false)
	pageE.checkPending(ctx, "user5")
}

func TestInvalidateNotifications(t *testing.T) {

	var mu sync.Mutex
	var sent []string
	monitor := &event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {

		if e.CommandName == "update" || e.CommandName == "find" {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, e.CommandName)
		}
	}}

	useNotificationsTestDatabase(t, options.Client().SetMonitor(monitor))
	ctx := context.Background()
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	now := base.Add(24 * time.Hour)
	otherTime := now.Add(time.Hour)

	//the update and find commands sent since the last call, clearing them
	takeSent := func() []string {

		mu.Lock()
		defer mu.Unlock()
		got := sent
		sent = nil
		return got
	}

	//stores count pending suggestions for user and returns them as listed
	listPending := func(user string, count int) []*Notification {

		t.Helper()
		for i := range count {
			n := newNotification(user, SuggestedMerge{SetID: bson.NewObjectID()}, base.Add(time.Duration(i)*time.Minute))
			n.ID, n.Status = bson.NewObjectID(), StatusPending
			storeNotification(t, n)
		}

		page, err := listNotifications(ctx, user, listQuery{limit: 100})
		if err != nil {
			t.Fatal(err)
		}

		entries := make([]*Notification, len(page.Notifications))
		for i := range page.Notifications {
			entries[i] = &page.Notifications[i]
		}
		return entries
	}

	//sets fields on the stored notification id, as another writer would
	change := func(id bson.ObjectID, fields bson.M) {

		t.Helper()
		if _, err := Collection.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": fields}); err != nil {
			t.Fatal(err)
		}
	}

	load := func(id bson.ObjectID) Notification {

		t.Helper()
		var n Notification
		if err := Collection.FindOne(ctx, bson.M{"_id": id}).Decode(&n); err != nil {
			t.Fatalf("loading notification %s: %v", id.Hex(), err)
		}
		return n
	}

	//invalidates entries at now and returns the commands it sent
	invalidate := func(entries []*Notification) ([]string, error) {

		takeSent()
		err := invalidateNotifications(ctx, entries, now)
		return takeSent(), err
	}

	checkInvalidated := func(part string, n *Notification) {

		t.Helper()
		stored := load(n.ID)
		if stored.Status != StatusInvalid || !stored.UpdatedAt.Equal(now) || n.Status != StatusInvalid || !n.UpdatedAt.Equal(now) {
			t.Errorf("%s: stored %q at %v, entry %q at %v; want both invalid at %v", part, stored.Status, stored.UpdatedAt, n.Status, n.UpdatedAt, now)
		}
	}

	//fails unless n's entry is still as read (was) and n is stored as status at updated
	checkAsRead := func(part string, n *Notification, was Notification, status Status, updated time.Time) {

		t.Helper()
		stored := load(n.ID)
		if stored.Status != status || !stored.UpdatedAt.Equal(updated) || n.Status != was.Status || !n.UpdatedAt.Equal(was.UpdatedAt) {
			t.Errorf("%s: stored %q at %v, entry %q at %v; want stored %q at %v, entry %q at %v",
				part, stored.Status, stored.UpdatedAt, n.Status, n.UpdatedAt, status, updated, was.Status, was.UpdatedAt)
		}
	}

	//a. nothing stale, nothing sent
	if commands, err := invalidate(nil); err != nil || len(commands) != 0 {
		t.Errorf("a. empty: sent %v, err %v; want nothing sent and no error", commands, err)
	}

	//b. all unchanged: one update, and every one landed
	entriesB := listPending("userB", 3)
	if commands, err := invalidate(entriesB); err != nil || !slices.Equal(commands, []string{"update"}) {
		t.Errorf("b. all unchanged: sent %v, err %v; want one update", commands, err)
	}

	for _, n := range entriesB {
		checkInvalidated("b. all unchanged", n)
	}

	//c. mixed: one unchanged, one retargeted to exactly now, one invalidated by another writer
	entriesC := listPending("userC", 3)
	kept, retargeted, otherInvalid := entriesC[0], entriesC[1], entriesC[2]
	wasRetargeted, wasOtherInvalid := *retargeted, *otherInvalid
	change(retargeted.ID, bson.M{"updated_at": now})
	change(otherInvalid.ID, bson.M{"status": StatusInvalid, "updated_at": otherTime})
	if commands, err := invalidate(entriesC); err != nil || !slices.Equal(commands, []string{"update", "find"}) {
		t.Errorf("c. mixed: sent %v, err %v; want one update, then one find", commands, err)
	}

	checkInvalidated("c. the unchanged one", kept)
	checkAsRead("c. the one retargeted to now", retargeted, wasRetargeted, StatusPending, now)
	checkAsRead("c. the one another writer invalidated", otherInvalid, wasOtherInvalid, StatusInvalid, otherTime)

	//d. none landed: one update, no lookup
	entriesD := listPending("userD", 2)
	wasD := []Notification{*entriesD[0], *entriesD[1]}
	for _, n := range entriesD {
		change(n.ID, bson.M{"updated_at": otherTime})
	}

	if commands, err := invalidate(entriesD); err != nil || !slices.Equal(commands, []string{"update"}) {
		t.Errorf("d. none landed: sent %v, err %v; want one update", commands, err)
	}

	for i, n := range entriesD {
		checkAsRead("d. none landed", n, wasD[i], StatusPending, otherTime)
	}

	//e. the update applied but its reply lost: an error, and the entries as read
	entriesE := listPending("userE", 2)
	wasE := []Notification{*entriesE[0], *entriesE[1]}
	direct := Collection
	cutDB, cutNextReply := testdb.ConnectWithReplyCut(t, direct.Database().Name())
	Collection = cutDB.Collection(direct.Name())
	cutNextReply()
	err := invalidateNotifications(ctx, entriesE, now)
	Collection = direct
	if err == nil {
		t.Error("e. reply lost: no error, want the lost reply's")
	}

	for i, n := range entriesE {
		checkAsRead("e. reply lost", n, wasE[i], StatusInvalid, now)
	}
}
