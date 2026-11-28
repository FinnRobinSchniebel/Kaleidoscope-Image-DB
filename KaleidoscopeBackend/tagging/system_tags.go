package tagging

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"

	"Kaleidoscopedb/Backend/KaleidoscopeBackend/imageset"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/services"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// RegistrationHookFunc implements services.RegistrationListener, keeping the
// Untracked system tag in sync with service connect/disconnect.
type RegistrationHookFunc struct{}

func (RegistrationHookFunc) OnServiceRegistrationChanged(userId, serviceName string) {
	if err := RecomputeUntrackedForService(userId, serviceName); err != nil {
		log.Printf("------ Warning: recomputing Untracked tag for user [%s] service [%s]: %s ------", userId, serviceName, err)
	}
}

// SystemTagProvisionerFunc implements authutil.SystemTagProvisioner,
// eagerly creating a new account's system AutoTags at registration.
type SystemTagProvisionerFunc struct{}

func (SystemTagProvisionerFunc) CreateSystemAutoTagsForUser(userID bson.ObjectID) error {
	return createSystemAutoTags(userID)
}

// createSystemAutoTags creates the three system AutoTags for userID in a
// single insert, with no existing-doc check - only valid for a userID that
// has never had these tags, i.e. a just-created account.
func createSystemAutoTags(userID bson.ObjectID) error {
	docs := make([]interface{}, len(systemAutoTagNames))
	for i, name := range systemAutoTagNames {
		docs[i] = AutoTagDoc{ID: bson.NewObjectID(), UserID: userID, Name: name, System: true}
	}
	if _, err := AutoTagsDB.InsertMany(context.Background(), docs); err != nil {
		return fmt.Errorf("creating system auto tags: %w", err)
	}
	return nil
}

// isLostMedia reports whether every one of sources has SourceMissing set.
// False for a set with no sources at all - there's nothing to have gone missing.
func isLostMedia(sources []imageset.SourceInfo) bool {
	if len(sources) == 0 {
		return false
	}
	for _, s := range sources {
		if !s.SourceMissing {
			return false
		}
	}
	return true
}

// isUntracked reports whether some active image of set is attributed only to
// untracked sources: flagged ones, or ones whose service isn't registered for
// userID. A set with no active image is untracked when no source is tracked.
func isUntracked(userID string, set *imageset.ImageSetMongo) bool {

	tracked := make(map[bson.ObjectID]bool)
	anyTracked := false
	for _, src := range set.Sources {

		if src.Untracked || !services.DefaultScheduler.IsUserRegistered(src.Name, userID) {
			continue
		}

		anyTracked = true
		for _, id := range src.AttributedTo {
			tracked[id] = true
		}
	}

	anyActive := false
	for _, img := range set.Image {

		if !img.IsImageActive {
			continue
		}

		anyActive = true
		if !tracked[img.ID] {
			return true
		}
	}
	return !anyActive && !anyTracked
}

// ensureSystemAutoTags returns the AutoTag ids for names (each expected to
// be one of the reserved system tag names), creating any that don't yet
// exist for userID. Races on first creation are resolved by re-fetching,
// relying on the existing {user_id, name} unique index (see
// findAutoTagsByNames/insertAutoTag/findAutoTagByName in auto_tags.go, the
// file that owns AutoTagsDB).
func ensureSystemAutoTags(userID bson.ObjectID, names []string) (map[string]bson.ObjectID, error) {
	existing, err := findAutoTagsByNames(userID, names)
	if err != nil {
		return nil, fmt.Errorf("resolving system auto tags: %w", err)
	}

	result := make(map[string]bson.ObjectID, len(names))
	for _, d := range existing {
		result[d.Name] = d.ID
	}

	for _, name := range names {
		if _, ok := result[name]; ok {
			continue
		}
		doc := AutoTagDoc{ID: bson.NewObjectID(), UserID: userID, Name: name, System: true}
		if err := insertAutoTag(doc); err != nil {
			if !errors.Is(err, ErrAutoTagNameExists) {
				return nil, fmt.Errorf("creating system auto tag %q: %w", name, err)
			}
			found, ferr := findAutoTagByName(userID, name)
			if ferr != nil {
				return nil, fmt.Errorf("resolving system auto tag %q after race: %w", name, ferr)
			}
			result[name] = found.ID
			continue
		}
		result[name] = doc.ID
	}
	return result, nil
}

// RecomputeSystemTags reconciles set's Lost Media/Untracked membership
// against its current sources and images, mutating set.AutoTags/set.Tags in
// place and adjusting stored counts; the count adjustment is its last write.
// Like ProcessSourceTags, it does not persist set; callers must write
// autotags/tags themselves, then refresh Untagged (RefreshUntaggedCount).
// The returned change is empty when no count changed.
func RecomputeSystemTags(userID string, set *imageset.ImageSetMongo) (imageset.TagCountChange, error) {
	uid, err := bson.ObjectIDFromHex(userID)
	if err != nil {
		return imageset.TagCountChange{}, fmt.Errorf("parsing user id: %w", err)
	}
	want := map[string]bool{
		lostMediaTagName: isLostMedia(set.Sources),
		untrackedTagName: isUntracked(userID, set),
	}
	ids, err := ensureSystemAutoTags(uid, slices.Collect(maps.Keys(want)))
	if err != nil {
		return imageset.TagCountChange{}, err
	}

	changed := false
	for name, id := range ids {
		has := slices.Contains(set.AutoTags, id)
		if want[name] == has {
			continue
		}
		changed = true
		if want[name] {
			set.AutoTags = append(set.AutoTags, id)
		} else {
			set.AutoTags = slices.DeleteFunc(set.AutoTags, func(x bson.ObjectID) bool { return x == id })
		}
	}
	if !changed {
		return imageset.TagCountChange{}, nil
	}

	tagsBefore := slices.Clone(set.Tags)
	if err := rebuildTagsAndAdjustCounts(uid, set); err != nil {
		return imageset.TagCountChange{}, err
	}
	return imageset.TagCountChange{TagsBefore: tagsBefore, TagsAfter: slices.Clone(set.Tags)}, nil
}

// refreshUntaggedCount recomputes and stores Untagged's Count for userID.
func refreshUntaggedCount(userID bson.ObjectID) error {
	filter := imageset.EmptyTagsFilter()
	filter["kscope_userid"] = userID.Hex()
	n, err := imageset.Collection.CountDocuments(context.Background(), filter)
	if err != nil {
		return fmt.Errorf("counting untagged image sets: %w", err)
	}
	setCount := bson.M{"$set": bson.M{"count": int(n)}}
	res, err := AutoTagsDB.UpdateOne(context.Background(), bson.M{"user_id": userID, "name": untaggedTagName}, setCount)
	if err != nil {
		return fmt.Errorf("updating untagged count: %w", err)
	}
	if res.MatchedCount > 0 {
		return nil
	}
	ids, err := ensureSystemAutoTags(userID, []string{untaggedTagName})
	if err != nil {
		return err
	}
	if _, err := AutoTagsDB.UpdateByID(context.Background(), ids[untaggedTagName], setCount); err != nil {
		return fmt.Errorf("updating untagged count: %w", err)
	}
	return nil
}

// RecomputeUntrackedForService re-evaluates the Untracked system tag on every
// image set owned by userID that has a source named serviceName, when the
// user's registration for serviceName differs from the one the tags were last
// computed for (the Untracked tag's TrackedServices) or an earlier recompute
// may not have finished (RecomputingServices), then records it. Holds
// imageset.LockUserSets from the read of the tag through the record write.
func RecomputeUntrackedForService(userID, serviceName string) error {

	defer imageset.LockUserSets(userID)()
	uid, err := bson.ObjectIDFromHex(userID)
	if err != nil {
		return fmt.Errorf("parsing user id: %w", err)
	}

	untracked, err := findAutoTagByName(uid, untrackedTagName)
	if errors.Is(err, ErrAutoTagNotFound) {

		if _, err := ensureSystemAutoTags(uid, []string{untrackedTagName}); err != nil {
			return err
		}
		untracked, err = findAutoTagByName(uid, untrackedTagName)
	}

	if err != nil {
		return err
	}

	registered := services.DefaultScheduler.IsUserRegistered(serviceName, userID)
	recomputing := slices.Contains(untracked.RecomputingServices, serviceName)
	if !recomputing && slices.Contains(untracked.TrackedServices, serviceName) == registered {
		return nil
	}

	if !recomputing {
		if err := markServiceRecomputing(untracked.ID, serviceName); err != nil {
			return err
		}
	}

	cursor, err := imageset.Collection.Find(context.Background(), bson.M{"kscope_userid": userID, "sources.name": serviceName})
	if err != nil {
		return fmt.Errorf("finding sets for service %q: %w", serviceName, err)
	}
	defer cursor.Close(context.Background())

	var sets []imageset.ImageSetMongo
	if err := cursor.All(context.Background(), &sets); err != nil {
		return fmt.Errorf("finding sets for service %q: %w", serviceName, err)
	}

	if err := setAutoTagOnSets(uid, untracked.ID, sets, func(s imageset.ImageSetMongo) bool {
		return isUntracked(userID, &s)
	}); err != nil {
		return fmt.Errorf("updating untracked tag for service %q: %w", serviceName, err)
	}
	return recordTrackedService(untracked.ID, serviceName, registered)
}

// markServiceRecomputing adds serviceName to the recomputing list of the
// Untracked tag tagID, before a recompute touches any set.
func markServiceRecomputing(tagID bson.ObjectID, serviceName string) error {

	update := bson.M{"$addToSet": bson.M{"recomputing_services": serviceName}}
	if _, err := AutoTagsDB.UpdateByID(context.Background(), tagID, update); err != nil {
		return fmt.Errorf("marking service %q recomputing: %w", serviceName, err)
	}
	return nil
}

// recordTrackedService records on the Untracked tag tagID whether its sets'
// tags now count serviceName as connected, and takes serviceName off the
// recomputing list, in one update.
func recordTrackedService(tagID bson.ObjectID, serviceName string, tracked bool) error {

	update := bson.M{"$pull": bson.M{"recomputing_services": serviceName, "tracked_services": serviceName}}
	if tracked {
		update = bson.M{
			"$pull":     bson.M{"recomputing_services": serviceName},
			"$addToSet": bson.M{"tracked_services": serviceName},
		}
	}

	if _, err := AutoTagsDB.UpdateByID(context.Background(), tagID, update); err != nil {
		return fmt.Errorf("recording service %q tracked state: %w", serviceName, err)
	}
	return nil
}

// RepairUntrackedAfterRestore runs RecomputeUntrackedForService for every
// service an Untracked tag records as connected or recomputing, fixing tags a
// crash or a hand-edited service entry left stale. failedServices (whose
// restore failed, so their registrations are unknown) are skipped. Call it
// after RestoreAllSchedules; a failed recompute is logged and retried at the
// next startup.
func RepairUntrackedAfterRestore(failedServices []string) error {

	filter := bson.M{"name": untrackedTagName, "system": true, "$or": bson.A{
		bson.M{"tracked_services.0": bson.M{"$exists": true}},
		bson.M{"recomputing_services.0": bson.M{"$exists": true}},
	}}
	projection := bson.M{"user_id": 1, "tracked_services": 1, "recomputing_services": 1}

	cursor, err := AutoTagsDB.Find(context.Background(), filter, options.Find().SetProjection(projection))
	if err != nil {
		return fmt.Errorf("finding untracked tags to repair: %w", err)
	}
	defer cursor.Close(context.Background())

	var docs []AutoTagDoc
	if err := cursor.All(context.Background(), &docs); err != nil {
		return fmt.Errorf("finding untracked tags to repair: %w", err)
	}

	for _, doc := range docs {

		userID := doc.UserID.Hex()
		for _, name := range union(doc.TrackedServices, doc.RecomputingServices) {

			if slices.Contains(failedServices, name) {
				continue
			}

			if err := RecomputeUntrackedForService(userID, name); err != nil {
				log.Printf("------ Warning: repairing Untracked tag for user [%s] service [%s]: %s ------", userID, name, err)
			}
		}
	}
	return nil
}

// ResolveTagTerm resolves term (a tag name or partial name from a search
// query) to the ids of every AutoTag whose Name contains it. If the
// reserved Untagged AutoTag matches by name, its id is excluded from ids
// and matchEmpty is set instead, since its id never appears literally in
// any set's Tags.
func ResolveTagTerm(userID string, term string) ([]string, bool, error) {
	uid, err := bson.ObjectIDFromHex(userID)
	if err != nil {
		return nil, false, fmt.Errorf("parsing user id: %w", err)
	}
	matched, err := SearchAutoTagIDsByName(uid, term)
	if err != nil {
		return nil, false, err
	}
	if len(matched) == 0 {
		return nil, false, nil
	}

	ids, err := ensureSystemAutoTags(uid, []string{untaggedTagName})
	if err != nil {
		return nil, false, err
	}
	untaggedID := ids[untaggedTagName]

	remaining := make([]string, 0, len(matched))
	matchEmpty := false
	for _, id := range matched {
		if id == untaggedID {
			matchEmpty = true
			continue
		}
		remaining = append(remaining, id.Hex())
	}
	return remaining, matchEmpty, nil
}
