//go:build integration

package imageset

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"context"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestFindInvalidNotifications(t *testing.T) {

	useTestDatabase(t, fakeTagger{})
	ctx := context.Background()

	source := func(name, id string, state ImageChangeState) SourceInfo {
		return SourceInfo{Name: name, SourceID: id, ImageChangeState: state}
	}

	//user1's pending update for pixiv/7 in setID
	update := func(setID bson.ObjectID) notification.Notification {
		key := notification.PendingUpdateKey{SetID: setID, Service: "pixiv", SourceID: "7"}
		return notification.Notification{ID: bson.NewObjectID(), UserID: "user1", Type: notification.TypePendingImageUpdate,
			Status: notification.StatusPending, Payload: notification.PendingImageUpdate{PendingUpdateKey: key}}
	}

	//user1's pending suggestion for own with candidates
	suggestion := func(own bson.ObjectID, candidates ...notification.MergeCandidate) notification.Notification {
		return notification.Notification{ID: bson.NewObjectID(), UserID: "user1", Type: notification.TypeSuggestedMerge,
			Status: notification.StatusPending, Payload: notification.SuggestedMerge{SetID: own, Candidates: candidates}}
	}

	//a candidate setID matching image in the suggestion's set with candidateImage in setID
	candidate := func(setID, image, candidateImage bson.ObjectID) notification.MergeCandidate {
		return notification.MergeCandidate{SetID: setID, Pairs: []notification.ImagePair{{ImageID: image, CandidateImageID: candidateImage, Match: notification.MatchExact}}}
	}

	pendingSet, noneSet, declinedSet, otherSourceSet, otherServiceSet, user2Set := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	x, y, z, w := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	x1, x2, y1, z1, w1 := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	gone1, gone2, gone3, goneImage := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()

	insertSets(t,
		ImageSetMongo{ID: pendingSet, KscopeUserId: "user1", Sources: []SourceInfo{source("pixiv", "7", ImageChangePending)}},
		ImageSetMongo{ID: noneSet, KscopeUserId: "user1", Sources: []SourceInfo{source("pixiv", "7", ImageChangeNone)}},
		ImageSetMongo{ID: declinedSet, KscopeUserId: "user1", Sources: []SourceInfo{source("pixiv", "7", ImageChangeDeclined)}},
		ImageSetMongo{ID: otherSourceSet, KscopeUserId: "user1", Sources: []SourceInfo{source("pixiv", "8", ImageChangePending)}},
		ImageSetMongo{ID: otherServiceSet, KscopeUserId: "user1", Sources: []SourceInfo{source("zipsrc", "7", ImageChangePending)}},
		ImageSetMongo{ID: user2Set, KscopeUserId: "user2", Sources: []SourceInfo{source("pixiv", "7", ImageChangePending)}},
		ImageSetMongo{ID: x, KscopeUserId: "user1", Image: []ImageInfo{{ID: x1}, {ID: x2}}},
		ImageSetMongo{ID: y, KscopeUserId: "user1", Image: []ImageInfo{{ID: y1}}},
		ImageSetMongo{ID: z, KscopeUserId: "user1", Image: []ImageInfo{{ID: z1}}},
		ImageSetMongo{ID: w, KscopeUserId: "user2", Image: []ImageInfo{{ID: w1}}},
	)

	cases := []struct {
		name  string
		n     notification.Notification
		valid bool
	}{
		{"an update whose copy is pending", update(pendingSet), true},
		{"an update whose copy is none", update(noneSet), false},
		{"an update whose copy is declined", update(declinedSet), false},
		{"an update whose set holds only another source", update(otherSourceSet), false},
		{"an update whose set holds the source ID under another service", update(otherServiceSet), false},
		{"an update whose set is gone", update(gone1), false},
		{"an update naming user2's set", update(user2Set), false},
		{"a suggestion with one live candidate", suggestion(x, candidate(y, x1, y1)), true},
		{"a suggestion with a gone candidate and a live one", suggestion(x, candidate(gone1, x1, goneImage), candidate(y, x2, y1)), true},
		{"a suggestion whose candidates are all gone", suggestion(x, candidate(gone1, x1, goneImage), candidate(gone2, x2, goneImage)), false},
		{"a suggestion whose own set is gone", suggestion(gone3, candidate(y, goneImage, y1)), false},
		{"a suggestion whose only candidate lacks its matched image", suggestion(x, candidate(z, x1, goneImage)), false},
		{"a suggestion whose own set lacks its matched image", suggestion(x, candidate(z, goneImage, z1)), false},
		{"a suggestion whose only candidate is user2's", suggestion(x, candidate(w, x1, w1)), false},
	}

	pending := make([]notification.Notification, len(cases))
	for i, tt := range cases {
		pending[i] = tt.n
	}

	invalid, err := NotificationValidator{}.FindInvalidNotifications(ctx, "user1", pending)
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range cases {

		if got := !slices.Contains(invalid, tt.n.ID); got != tt.valid {
			t.Errorf("%s: valid %t, want %t", tt.name, got, tt.valid)
		}
	}

	if len(invalid) != 11 {
		t.Errorf("%d IDs returned, want the 11 invalid ones once each", len(invalid))
	}

	//the lock: a suggestion published before its set's insert, as an import does under the lock
	early, n1 := bson.NewObjectID(), bson.NewObjectID()
	published := suggestion(early, candidate(y, n1, y1))
	unlock := LockUserSets("user1")
	result := make(chan []bson.ObjectID, 1)
	go func() {

		ids, err := NotificationValidator{}.FindInvalidNotifications(ctx, "user1", []notification.Notification{published})
		if err != nil {
			t.Error(err)
		}
		result <- ids
	}()

	select {
	case ids := <-result:
		if len(ids) != 0 {
			t.Errorf("lock held: returned %v, want none (the check skipped)", ids)
		}
	case <-time.After(time.Second):
		unlock()
		<-result
		t.Fatal("lock held: the check waited for the lock")
	}

	insertSets(t, ImageSetMongo{ID: early, KscopeUserId: "user1", Image: []ImageInfo{{ID: n1}}})
	unlock()
	if ids, err := (NotificationValidator{}).FindInvalidNotifications(ctx, "user1", []notification.Notification{published}); err != nil || len(ids) != 0 {
		t.Errorf("once inserted: returned %v (%v), want none", ids, err)
	}

	never := suggestion(bson.NewObjectID(), candidate(y, n1, y1))
	if ids, err := (NotificationValidator{}).FindInvalidNotifications(ctx, "user1", []notification.Notification{never}); err != nil || !slices.Equal(ids, []bson.ObjectID{never.ID}) {
		t.Errorf("lock free, own set never stored: returned %v (%v), want its ID", ids, err)
	}
}
