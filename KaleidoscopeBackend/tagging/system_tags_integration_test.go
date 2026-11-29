//go:build integration

package tagging

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"Kaleidoscopedb/Backend/KaleidoscopeBackend/imageset"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/services"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/testdb"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// useTaggingTestDatabase points imageset.Collection, AutoTagsDB and
// SourceTagsDB at a throwaway database until the test ends.
func useTaggingTestDatabase(t *testing.T) {

	t.Helper()
	db := testdb.CreateDatabase(t)
	oldSets, oldAutoTags, oldSourceTags := imageset.Collection, AutoTagsDB, SourceTagsDB
	imageset.Collection, AutoTagsDB, SourceTagsDB = db.Collection("imagesets"), db.Collection("autotags"), db.Collection("sourcetags")
	t.Cleanup(func() { imageset.Collection, AutoTagsDB, SourceTagsDB = oldSets, oldAutoTags, oldSourceTags })
}

// registerTestUsers registers service on services.DefaultScheduler with users
// in its rotation until the test ends. Registering a service again drops its
// users, so each service is registered once.
func registerTestUsers(t *testing.T, service string, users ...string) {

	t.Helper()
	services.DefaultScheduler.RegisterService(service, services.ServiceConfig{})
	for _, user := range users {

		if err := services.DefaultScheduler.AddUser(service, user); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { services.DefaultScheduler.RemoveUser(service, user) })
	}
}

// newTrackedTestSet returns user's set with one active image per source,
// each attributed to that source, and empty tag fields.
func newTrackedTestSet(user string, sourceNames ...string) imageset.ImageSetMongo {

	set := imageset.ImageSetMongo{ID: bson.NewObjectID(), KscopeUserId: user, AutoTags: []bson.ObjectID{}, Tags: []string{}}
	for i, name := range sourceNames {

		img := imageset.ImageInfo{ID: bson.NewObjectID(), IsImageActive: true}
		set.Image = append(set.Image, img)
		set.Sources = append(set.Sources, imageset.SourceInfo{Name: name, SourceID: strconv.Itoa(i + 1), AttributedTo: []bson.ObjectID{img.ID}})
	}
	return set
}

func insertTestSets(t *testing.T, sets ...imageset.ImageSetMongo) {

	t.Helper()
	for _, set := range sets {
		if _, err := imageset.Collection.InsertOne(context.Background(), set); err != nil {
			t.Fatalf("inserting set %s: %v", set.ID.Hex(), err)
		}
	}
}

func loadTestSet(t *testing.T, id bson.ObjectID) imageset.ImageSetMongo {

	t.Helper()
	var set imageset.ImageSetMongo
	if err := imageset.Collection.FindOne(context.Background(), bson.M{"_id": id}).Decode(&set); err != nil {
		t.Fatalf("loading set %s: %v", id.Hex(), err)
	}
	return set
}

// loadUntrackedTag returns user's Untracked tag document, creating it first
// if it doesn't exist yet.
func loadUntrackedTag(t *testing.T, user string) AutoTagDoc {

	t.Helper()
	uid, err := bson.ObjectIDFromHex(user)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := ensureSystemAutoTags(uid, []string{untrackedTagName}); err != nil {
		t.Fatal(err)
	}

	doc, err := findAutoTagByName(uid, untrackedTagName)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// hasTestTag reports whether the stored set carries tagID in both autotags and tags.
func hasTestTag(t *testing.T, setID, tagID bson.ObjectID) bool {

	t.Helper()
	set := loadTestSet(t, setID)
	inAutoTags, inTags := slices.Contains(set.AutoTags, tagID), slices.Contains(set.Tags, tagID.Hex())
	if inAutoTags != inTags {
		t.Fatalf("set %s has the tag in autotags %t but in tags %t", setID.Hex(), inAutoTags, inTags)
	}
	return inAutoTags
}

func TestRecomputeUntrackedForService(t *testing.T) {

	useTaggingTestDatabase(t)
	const rec, kept = "recompute-rec", "recompute-kept"
	user := bson.NewObjectID().Hex()
	registerTestUsers(t, rec, user)
	registerTestUsers(t, kept, user)

	s1, s2 := newTrackedTestSet(user, rec), newTrackedTestSet(user, rec, kept)
	insertTestSets(t, s1, s2)

	recompute := func(step string) {

		t.Helper()
		if err := RecomputeUntrackedForService(user, rec); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}

	recompute("a")
	tag := loadUntrackedTag(t, user)
	if hasTestTag(t, s1.ID, tag.ID) || hasTestTag(t, s2.ID, tag.ID) {
		t.Error("a: a set is tagged while every image is tracked")
	}

	services.DefaultScheduler.RemoveUser(rec, user)
	recompute("b")
	tag = loadUntrackedTag(t, user)
	if !hasTestTag(t, s1.ID, tag.ID) || !hasTestTag(t, s2.ID, tag.ID) || tag.Count != 2 {
		t.Errorf("b: tagged %t/%t, count %d; want both tagged and 2", hasTestTag(t, s1.ID, tag.ID), hasTestTag(t, s2.ID, tag.ID), tag.Count)
	}

	for _, id := range []bson.ObjectID{s1.ID, s2.ID} {
		for _, src := range loadTestSet(t, id).Sources {
			if src.Untracked {
				t.Errorf("b: set %s's %s copy got the flag; a disconnect never flags", id.Hex(), src.Name)
			}
		}
	}

	if err := services.DefaultScheduler.AddUser(rec, user); err != nil {
		t.Fatal(err)
	}
	recompute("c")
	tag = loadUntrackedTag(t, user)
	if hasTestTag(t, s1.ID, tag.ID) || hasTestTag(t, s2.ID, tag.ID) || tag.Count != 0 {
		t.Errorf("c: tagged %t/%t, count %d; want neither tagged and 0", hasTestTag(t, s1.ID, tag.ID), hasTestTag(t, s2.ID, tag.ID), tag.Count)
	}
}
