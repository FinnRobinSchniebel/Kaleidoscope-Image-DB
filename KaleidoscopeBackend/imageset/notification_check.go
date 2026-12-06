package imageset

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"context"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// NotificationValidator is the notification.ValidityChecker set in main.go,
// judging pending notifications against the user's sets.
type NotificationValidator struct{}

// FindInvalidNotifications returns the IDs among pending (all in status
// pending) that the user's sets no longer back. It only tries the user's set
// lock: when that's busy it returns none, leaving the check to a later list.
func (NotificationValidator) FindInvalidNotifications(ctx context.Context, userID string, pending []notification.Notification) ([]bson.ObjectID, error) {

	mu := findUserSetLock(userID)
	if !mu.TryLock() {
		return nil, nil
	}

	defer mu.Unlock()
	return findInvalidNotifications(ctx, userID, pending)
}

// collectReferencedSetIDs returns the sets pending names, each once: a pending
// update's set, and a suggestion's own set and its candidates'.
func collectReferencedSetIDs(pending []notification.Notification) []bson.ObjectID {

	var ids []bson.ObjectID
	add := func(id bson.ObjectID) {

		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	for _, n := range pending {

		switch p := n.Payload.(type) {
		case notification.PendingImageUpdate:
			add(p.SetID)
		case notification.SuggestedMerge:
			add(p.SetID)
			for _, candidate := range p.Candidates {
				add(candidate.SetID)
			}
		}
	}
	return ids
}

// hasPendingCopy reports whether key's set is in sets and holds key's copy,
// still pending.
func hasPendingCopy(sets map[bson.ObjectID]*ImageSetMongo, key notification.PendingUpdateKey) bool {

	set, ok := sets[key.SetID]
	if !ok {
		return false
	}

	copyOf := SourceInfo{Name: key.Service, SourceID: key.SourceID}
	index := slices.IndexFunc(set.Sources, func(src SourceInfo) bool { return SameSource(src, copyOf) })
	return index >= 0 && set.Sources[index].ImageChangeState == ImageChangePending
}

// canStillMerge reports whether s's own set is in sets with at least one
// candidate still possible: the candidate's set is in sets and every pair's
// images are still in their sets.
func canStillMerge(sets map[bson.ObjectID]*ImageSetMongo, s notification.SuggestedMerge) bool {

	own, ok := sets[s.SetID]
	if !ok {
		return false
	}

	hasImage := func(set *ImageSetMongo, id bson.ObjectID) bool {
		return slices.ContainsFunc(set.Image, func(img ImageInfo) bool { return img.ID == id })
	}

	for _, candidate := range s.Candidates {

		other, ok := sets[candidate.SetID]
		if !ok {
			continue
		}

		pairsThere := true
		for _, pair := range candidate.Pairs {

			if !hasImage(own, pair.ImageID) || !hasImage(other, pair.CandidateImageID) {
				pairsThere = false
				break
			}
		}

		if pairsThere {
			return true
		}
	}
	return false
}

// findInvalidNotifications returns the IDs among pending (all in status
// pending) that the user's sets no longer back. The caller holds the user's
// set lock: a new set's suggestion is published before the set is inserted.
func findInvalidNotifications(ctx context.Context, userID string, pending []notification.Notification) ([]bson.ObjectID, error) {

	loaded, err := loadSetReferences(ctx, userID, collectReferencedSetIDs(pending))
	if err != nil {
		return nil, err
	}

	sets := make(map[bson.ObjectID]*ImageSetMongo, len(loaded))
	for i := range loaded {
		sets[loaded[i].ID] = &loaded[i]
	}

	var invalid []bson.ObjectID
	for _, n := range pending {

		switch p := n.Payload.(type) {
		case notification.PendingImageUpdate:
			if !hasPendingCopy(sets, p.PendingUpdateKey) {
				invalid = append(invalid, n.ID)
			}
		case notification.SuggestedMerge:
			if !canStillMerge(sets, p) {
				invalid = append(invalid, n.ID)
			}
		}
	}
	return invalid, nil
}
