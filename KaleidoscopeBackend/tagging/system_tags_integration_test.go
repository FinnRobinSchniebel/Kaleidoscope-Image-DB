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
// users, so each service is registered once. The registration hook is nil in
// tests, so nothing fires.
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

// setTestTag adds or removes tagID on the stored set directly, bypassing the counts.
func setTestTag(t *testing.T, setID, tagID bson.ObjectID, on bool) {

	t.Helper()
	op := "$pull"
	if on {
		op = "$addToSet"
	}

	update := bson.M{op: bson.M{"autotags": tagID, "tags": tagID.Hex()}}
	if _, err := imageset.Collection.UpdateByID(context.Background(), setID, update); err != nil {
		t.Fatal(err)
	}
}

func TestRecomputeUntrackedForServiceFollowsRecord(t *testing.T) {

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

	if !slices.Equal(tag.TrackedServices, []string{rec}) || len(tag.RecomputingServices) != 0 {
		t.Errorf("a: record %v, recomputing %v; want [%s] and none", tag.TrackedServices, tag.RecomputingServices, rec)
	}

	services.DefaultScheduler.RemoveUser(rec, user)
	recompute("b")
	tag = loadUntrackedTag(t, user)
	if !hasTestTag(t, s1.ID, tag.ID) || !hasTestTag(t, s2.ID, tag.ID) || tag.Count != 2 {
		t.Errorf("b: tagged %t/%t, count %d; want both tagged and 2", hasTestTag(t, s1.ID, tag.ID), hasTestTag(t, s2.ID, tag.ID), tag.Count)
	}

	if slices.Contains(tag.TrackedServices, rec) {
		t.Errorf("b: record %v still lists %s after the disconnect", tag.TrackedServices, rec)
	}

	for _, id := range []bson.ObjectID{s1.ID, s2.ID} {
		for _, src := range loadTestSet(t, id).Sources {
			if src.Untracked {
				t.Errorf("b: set %s's %s copy got the flag; a disconnect never flags", id.Hex(), src.Name)
			}
		}
	}

	//a recompute would put the tag back, so it staying off shows the call skipped
	setTestTag(t, s1.ID, tag.ID, false)
	recompute("c")
	if hasTestTag(t, s1.ID, tag.ID) {
		t.Error("c: S1 was retagged, want the unchanged registration to skip the recompute")
	}

	if err := services.DefaultScheduler.AddUser(rec, user); err != nil {
		t.Fatal(err)
	}
	recompute("d")
	tag = loadUntrackedTag(t, user)
	if hasTestTag(t, s2.ID, tag.ID) || !slices.Equal(tag.TrackedServices, []string{rec}) {
		t.Errorf("d: S2 tagged %t, record %v; want untagged and [%s]", hasTestTag(t, s2.ID, tag.ID), tag.TrackedServices, rec)
	}

	if err := markServiceRecomputing(tag.ID, rec); err != nil {
		t.Fatal(err)
	}
	setTestTag(t, s1.ID, tag.ID, true)
	recompute("e")
	tag = loadUntrackedTag(t, user)
	if hasTestTag(t, s1.ID, tag.ID) || len(tag.RecomputingServices) != 0 {
		t.Errorf("e: S1 tagged %t, recomputing %v; want the listed recompute to run though the record agrees", hasTestTag(t, s1.ID, tag.ID), tag.RecomputingServices)
	}

	//a stored null autotags makes the tag's $addToSet fail
	broken := newTrackedTestSet(user, rec)
	broken.AutoTags = nil
	insertTestSets(t, broken)
	services.DefaultScheduler.RemoveUser(rec, user)
	if err := RecomputeUntrackedForService(user, rec); err == nil {
		t.Fatal("f: the recompute succeeded, want the null autotags to fail it")
	}

	tag = loadUntrackedTag(t, user)
	if !slices.Equal(tag.TrackedServices, []string{rec}) || !slices.Equal(tag.RecomputingServices, []string{rec}) {
		t.Errorf("f: record %v, recomputing %v; want the old record kept and %s still listed", tag.TrackedServices, tag.RecomputingServices, rec)
	}
}

func TestRepairUntrackedAfterRestore(t *testing.T) {

	useTaggingTestDatabase(t)
	const gone, here, broken = "repair-gone", "repair-here", "repair-broken"
	w, x, y, v, z := bson.NewObjectID().Hex(), bson.NewObjectID().Hex(), bson.NewObjectID().Hex(), bson.NewObjectID().Hex(), bson.NewObjectID().Hex()
	registerTestUsers(t, here, x, y, v)

	//each user's Untracked tag gets its record, recomputing list and count; nil lists stay absent
	type fixture struct {
		user, service        string
		tracked, recomputing []string
		tagged               bool
	}
	setIDs := make(map[string]bson.ObjectID)
	for _, f := range []fixture{
		{w, gone, []string{gone}, nil, false},
		{x, here, []string{here}, nil, true},
		{y, here, []string{here}, []string{here}, true},
		{v, here, nil, []string{here}, true},
		{z, broken, []string{broken}, nil, false},
	} {

		set := newTrackedTestSet(f.user, f.service)
		insertTestSets(t, set)
		setIDs[f.user] = set.ID
		tag := loadUntrackedTag(t, f.user)

		fields := bson.M{}
		if f.tracked != nil {
			fields["tracked_services"] = f.tracked
		}

		if f.recomputing != nil {
			fields["recomputing_services"] = f.recomputing
		}

		if f.tagged {
			fields["count"] = 1
			setTestTag(t, set.ID, tag.ID, true)
		}

		if _, err := AutoTagsDB.UpdateByID(context.Background(), tag.ID, bson.M{"$set": fields}); err != nil {
			t.Fatal(err)
		}
	}

	if err := RepairUntrackedAfterRestore([]string{broken}); err != nil {
		t.Fatal(err)
	}

	tagW := loadUntrackedTag(t, w)
	if !hasTestTag(t, setIDs[w], tagW.ID) || len(tagW.TrackedServices) != 0 {
		t.Errorf("W: tagged %t, record %v; want the crashed disconnect finished", hasTestTag(t, setIDs[w], tagW.ID), tagW.TrackedServices)
	}

	tagX := loadUntrackedTag(t, x)
	if !hasTestTag(t, setIDs[x], tagX.ID) || !slices.Equal(tagX.TrackedServices, []string{here}) {
		t.Errorf("X: tagged %t, record %v; want a registration matching its record left alone", hasTestTag(t, setIDs[x], tagX.ID), tagX.TrackedServices)
	}

	tagY := loadUntrackedTag(t, y)
	if hasTestTag(t, setIDs[y], tagY.ID) || len(tagY.RecomputingServices) != 0 {
		t.Errorf("Y: tagged %t, recomputing %v; want the unfinished recompute finished", hasTestTag(t, setIDs[y], tagY.ID), tagY.RecomputingServices)
	}

	tagV := loadUntrackedTag(t, v)
	if hasTestTag(t, setIDs[v], tagV.ID) || !slices.Equal(tagV.TrackedServices, []string{here}) || len(tagV.RecomputingServices) != 0 {
		t.Errorf("V: tagged %t, record %v, recomputing %v; want a service named only by the recomputing list recomputed",
			hasTestTag(t, setIDs[v], tagV.ID), tagV.TrackedServices, tagV.RecomputingServices)
	}

	tagZ := loadUntrackedTag(t, z)
	if hasTestTag(t, setIDs[z], tagZ.ID) || !slices.Equal(tagZ.TrackedServices, []string{broken}) {
		t.Errorf("Z: tagged %t, record %v; want a service whose restore failed skipped", hasTestTag(t, setIDs[z], tagZ.ID), tagZ.TrackedServices)
	}
}
