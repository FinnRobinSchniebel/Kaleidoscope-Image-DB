package imageset

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// mergePlan is what a merge decides before anything is written. It names image
// IDs only; applyMergePlan takes each image's entry from the two sets.
type mergePlan struct {
	survivor, absorbed *ImageSetMongo
	order              []bson.ObjectID                 //survivor's final image IDs, in order
	inactive           map[bson.ObjectID]bool          //IDs in order to mark inactive; the rest are active
	idMap              map[bson.ObjectID]bson.ObjectID //absorbed image ID to the ID it's kept under
	copiedFrom         map[bson.ObjectID]bson.ObjectID //a fresh-ID copy to the absorbed image it copies
	description        string
	scenario           mergeScenario //absorbed's images against survivor's; decides whose image-change states survive
}

// orderedImages returns the survivor's final image entries in plan.order, with
// flags from plan.inactive. Each is a survivor entry or a copy: an absorbed
// entry under its fresh ID and a new file name, with no low-res yet. Any other
// ID is an error, so the survivor never lists an absorbed set's file.
func (plan mergePlan) orderedImages() ([]ImageInfo, error) {

	absorbedEntries := make(map[bson.ObjectID]ImageInfo, len(plan.absorbed.Image))
	for _, img := range plan.absorbed.Image {
		absorbedEntries[img.ID] = img
	}

	survivorEntries := make(map[bson.ObjectID]ImageInfo, len(plan.survivor.Image))
	for _, img := range plan.survivor.Image {
		survivorEntries[img.ID] = img
	}

	images := make([]ImageInfo, len(plan.order))
	for i, id := range plan.order {

		img, found := survivorEntries[id]
		if sourceID, copied := plan.copiedFrom[id]; copied {
			img, found = absorbedEntries[sourceID]
			img.ID = id
			img.Name = ImageFileName(plan.survivor.Title, id, strings.TrimPrefix(filepath.Ext(img.Name), "."))
			img.LowResName = ""
		}

		if !found {
			return nil, fmt.Errorf("image %s is neither the survivor's nor a copy", id.Hex())
		}

		img.IsImageActive = !plan.inactive[id]
		images[i] = img
	}
	return images, nil
}

// mergeStoredSetIntoTargets writes set into each of its automatic targets, which
// survive and get their own copies of the images they gain, stopping at the
// first failure. set is removed once every write has landed. A failed write or
// removal keeps set: an interrupted merge, with removed false. The caller holds
// LockUserSets.
func mergeStoredSetIntoTargets(userID, ref string, set *ImageSetMongo, targets []mergeCandidate) (items []notification.ItemResult, outcomes []mergeTargetOutcome, removed bool) {

	for _, target := range targets {

		outcome, err := applyMergePlan(userID, makeAutoMergePlan(target, set))
		if err != nil {
			return append(items, notification.FailedItem(userID, ref, target.set.ID, fmt.Errorf("%w: %w", notification.ErrSaveFailed, err))), outcomes, false
		}

		reason := fmt.Sprintf("combined with set %s", set.ID.Hex())
		items = append(items, notification.ItemResult{Kind: notification.ItemUpdated, Ref: ref, SetID: target.set.ID, Reason: reason})

		outcomes = append(outcomes, outcome)
	}

	if err := removeMergedSet(userID, set); err != nil {
		return append(items, notification.FailedItem(userID, ref, set.ID, fmt.Errorf("%w: %w", notification.ErrSaveFailed, err))), outcomes, false
	}
	return items, outcomes, true
}

// makeAutoMergePlan makes the automatic merge's decisions for absorbed going
// into target, the survivor as the round classified it against absorbed's
// images: collapseMergedSetImagesByMatch's order (kept absorbed images become
// fresh-ID copies), an image inactive only when every copy of it was, the
// descriptions joined when they differ, and the target's scenario. Changes
// neither set.
func makeAutoMergePlan(target mergeCandidate, absorbed *ImageSetMongo) mergePlan {

	survivor := target.set
	images, idMap := collapseMergedSetImagesByMatch(target, absorbed)

	existing := make(map[bson.ObjectID]bool, len(survivor.Image)+len(absorbed.Image))
	for _, img := range slices.Concat(survivor.Image, absorbed.Image) {
		existing[img.ID] = true
	}

	activeCopy := make(map[bson.ObjectID]bool, len(absorbed.Image))
	copiedFrom := make(map[bson.ObjectID]bson.ObjectID)
	for _, img := range absorbed.Image {

		kept := idMap[img.ID]
		if img.IsImageActive {
			activeCopy[kept] = true
		}

		//a copy's ID is in neither set; absorbed order records a keeper before its repeats
		if _, recorded := copiedFrom[kept]; !existing[kept] && !recorded {
			copiedFrom[kept] = img.ID
		}
	}

	plan := mergePlan{
		survivor:    survivor,
		absorbed:    absorbed,
		order:       make([]bson.ObjectID, len(images)),
		inactive:    make(map[bson.ObjectID]bool),
		idMap:       idMap,
		copiedFrom:  copiedFrom,
		description: survivor.Description,
		scenario:    target.scenario,
	}
	for i, img := range images {

		plan.order[i] = img.ID
		if !img.IsImageActive && !activeCopy[img.ID] {
			plan.inactive[img.ID] = true
		}
	}

	if absorbed.Description != survivor.Description {
		plan.description = JoinDescriptions(survivor.Description, absorbed.Description)
	}
	return plan
}

// applyMergePlan writes plan.absorbed into plan.survivor and saves the survivor;
// the absorbed set stays until removeMergedSet. The survivor is changed in
// place, even when this fails. Sets sharing an image ID are refused, and nothing
// is written until the merged set passes checkAttribution; until the save lands,
// a failure removes the new links and undoes the counts, unless the save may
// have landed (isWritePossibleFromError). The outcome is only filled once the save
// landed. The caller holds LockUserSets.
func applyMergePlan(userID string, plan mergePlan) (mergeTargetOutcome, error) {

	survivor, absorbed := plan.survivor, plan.absorbed
	if survivor.KscopeUserId != userID || absorbed.KscopeUserId != userID {
		return mergeTargetOutcome{}, fmt.Errorf("sets %s and %s aren't both the user's", survivor.ID.Hex(), absorbed.ID.Hex())
	}

	if survivor.ID == absorbed.ID {
		return mergeTargetOutcome{}, fmt.Errorf("set %s can't be merged with itself", survivor.ID.Hex())
	}

	survivorHad := make(map[bson.ObjectID]bool, len(survivor.Image))
	for _, img := range survivor.Image {
		survivorHad[img.ID] = true
	}

	//removeMergedSet deletes every absorbed file, so a shared image would take the survivor's file with it
	for _, img := range absorbed.Image {
		if survivorHad[img.ID] {
			return mergeTargetOutcome{}, fmt.Errorf("sets %s and %s share image %s", survivor.ID.Hex(), absorbed.ID.Hex(), img.ID.Hex())
		}
	}

	before := slices.Clone(survivor.Image)

	images, err := plan.orderedImages()
	if err != nil {
		return mergeTargetOutcome{}, err
	}
	survivor.Image = images
	survivor.Description = plan.description
	indexes, heldCopies := mergeSourcesInto(plan)
	mergeSetFields(survivor, absorbed)

	if err := survivor.checkAttribution(); err != nil {
		return mergeTargetOutcome{}, err
	}

	// Until survivor's write lands or may have landed, a failure removes the new links and the counts recorded so far.
	committed := false
	var linked []string
	var counted []TagCountChange
	defer func() {

		if committed {
			return
		}

		for _, name := range linked {
			if err := os.Remove(filepath.Join(survivor.Path, name)); err != nil {
				log.Printf("------ Warning: removing link %s of failed merge into %s: %s ------", name, survivor.ID.Hex(), err)
			}
		}

		for i := len(counted) - 1; i >= 0; i-- {
			if err := Tagger.UndoTagCounts(userID, counted[i]); err != nil {
				log.Printf("------ Warning: undoing tag counts of failed merge into %s: %s ------", survivor.ID.Hex(), err)
			}
		}
	}()

	absorbedNames := make(map[bson.ObjectID]string, len(absorbed.Image))
	for _, img := range absorbed.Image {
		absorbedNames[img.ID] = img.Name
	}

	for i := range survivor.Image {

		gained := &survivor.Image[i]
		if survivorHad[gained.ID] {
			continue
		}

		sourceID, copied := plan.copiedFrom[gained.ID]
		if !copied {
			return mergeTargetOutcome{}, fmt.Errorf("image %s is new to set %s but isn't a copy", gained.ID.Hex(), survivor.ID.Hex())
		}

		//linked under its new name even within one folder
		if err := linkIntoFolder(absorbed.Path, absorbedNames[sourceID], survivor.Path, gained.Name); err != nil {
			return mergeTargetOutcome{}, err
		}
		linked = append(linked, gained.Name)
	}

	for a, index := range indexes {

		change, err := Tagger.ProcessSourceTags(userID, survivor, index, absorbed.Sources[a].Tags)
		if err != nil {
			return mergeTargetOutcome{}, fmt.Errorf("processing source tags: %w", err)
		}
		counted = append(counted, change)
	}

	change, err := Tagger.CombineTagOverrides(userID, survivor, absorbed.TagRuleOverrides)
	if err != nil {
		return mergeTargetOutcome{}, fmt.Errorf("combining tag overrides: %w", err)
	}
	counted = append(counted, change)

	if err := saveMergedSet(survivor, before); err != nil {
		committed = isWritePossibleFromError(err) //the stored survivor may list the new links
		return mergeTargetOutcome{}, err
	}
	committed = true
	refreshUntagged(userID)

	return mergeTargetOutcome{setID: survivor.ID, imagesAdded: len(survivor.Image) > len(before), heldCopies: heldCopies}, nil
}

// removeMergedSet removes absorbed once its content has been written into its
// targets: its files first (all its own, since a merge only links copies), then
// its document, then its counts, so a failure leaves the files listed for a
// retry rather than orphaned (an interrupted merge). The caller holds
// LockUserSets.
func removeMergedSet(userID string, absorbed *ImageSetMongo) error {

	if err := DeleteFilesFromInfoList(absorbed.Path, absorbed.Image); err != nil {
		log.Printf("------ Warning: interrupted merge: %s was merged, but its files couldn't all be removed ------", absorbed.ID.Hex())
		return fmt.Errorf("interrupted merge: removing files of %s: %w", absorbed.ID.Hex(), err)
	}

	if err := DeleteLowResFile(absorbed.Path, absorbed.ThumbNail); err != nil {
		log.Printf("------ Warning: interrupted merge: %s was merged, but its thumbnail couldn't be removed ------", absorbed.ID.Hex())
		return fmt.Errorf("interrupted merge: removing the thumbnail of %s: %w", absorbed.ID.Hex(), err)
	}

	absorbedIDs := make([]bson.ObjectID, len(absorbed.Image))
	for i, img := range absorbed.Image {
		absorbedIDs[i] = img.ID
	}

	if err := deleteCombinedSet(absorbed, absorbedIDs); err != nil {
		log.Printf("------ Warning: interrupted merge: %s was merged, but wasn't deleted ------", absorbed.ID.Hex())
		return fmt.Errorf("interrupted merge: %w", err)
	}

	if err := Tagger.RecordDeletion(userID, absorbed.Sources, absorbed.Tags); err != nil {
		log.Printf("------ Warning: undoing tag counts of merged set %s: %s ------", absorbed.ID.Hex(), err)
	}
	refreshUntagged(userID)
	return nil
}

// storedSetAsPreparedImages wraps a stored set's images as an incoming list for
// the lookup and classification. Media is left empty, so the result can't be
// written.
func storedSetAsPreparedImages(images []ImageInfo) []PreparedImage {

	prepared := make([]PreparedImage, len(images))
	for i, img := range images {
		prepared[i] = PreparedImage{Info: img, Plain: isPlain(img.PDQ)}
	}
	return prepared
}

// mergedSetExactMatches returns each image's pixel-identical images in set, in
// set order. A missing or malformed pixel hash never matches.
func mergedSetExactMatches(images []PreparedImage, set *ImageSetMongo) CollisionMap {

	matches := make(CollisionMap)
	for i, preparedImage := range images {

		if len(preparedImage.Info.Pixel) != pixelHashBytes {
			continue
		}

		for _, stored := range set.Image {
			if bytes.Equal(preparedImage.Info.Pixel, stored.Pixel) {
				matches[i] = append(matches[i], HashMatch{SetID: set.ID, ImageID: stored.ID, Exact: true})
			}
		}
	}
	return matches
}

// collapseMergedSetImages is collapseMergedSetImagesByMatch with survivor first
// classified against absorbed's images (mergedSetExactMatches).
func collapseMergedSetImages(survivor, absorbed *ImageSetMongo) (images []ImageInfo, idMap map[bson.ObjectID]bson.ObjectID) {

	incoming := storedSetAsPreparedImages(absorbed.Image)
	return collapseMergedSetImagesByMatch(classifyMergeCandidate(survivor, incoming, mergedSetExactMatches(incoming, survivor)), absorbed)
}

// collapseMergedSetImagesByMatch merges absorbed's images into a new list after
// target.set's. An absorbed image the survivor already has collapses into the
// survivor's copy, and repeats within absorbed into the first. The rest keep
// their entries under a fresh ID, so no two sets ever share an image, and are
// placed after the nearest earlier matched image (the automatic order). Every
// image keeps its stored flag. idMap maps every absorbed ID to the ID it is kept
// under. target must be classified against absorbed's images, in their order.
func collapseMergedSetImagesByMatch(target mergeCandidate, absorbed *ImageSetMongo) (images []ImageInfo, idMap map[bson.ObjectID]bson.ObjectID) {

	keeperOf, added := planImagesToMerge(storedSetAsPreparedImages(absorbed.Image), target)

	idMap = make(map[bson.ObjectID]bson.ObjectID, len(absorbed.Image))
	for i, img := range absorbed.Image {

		switch keeper := keeperOf[i]; {
		case keeper == -1:
			idMap[img.ID] = target.exactOf[i][0]
		case keeper == i:
			kept := img
			kept.ID = added[i].ID
			idMap[img.ID] = kept.ID
			added[i] = kept
		default:
			idMap[img.ID] = idMap[absorbed.Image[keeper].ID] //a keeper always comes before its repeats
		}
	}
	return placeMergedImages(target.set.Image, target, keeperOf, added), idMap
}

// mergeSourcesInto merges plan.absorbed's sources into plan.survivor in memory,
// with their attribution remapped through plan.idMap and deduped. The same
// source collapses into the survivor's copy (attribution unioned with the
// winning copy's order first, metadata from the absorbed copy only when
// doesIncomingSourceInfoWin, bookkeeping by collapseMergedSourceBookkeeping); any
// other is appended with no tags. Every copy's image-change state then follows
// plan.scenario (decideCombinedImageChangeState), and heldCopies holds each
// change to a hold. Returns each absorbed source's index in survivor.Sources,
// where the caller applies its tags with ProcessSourceTags.
func mergeSourcesInto(plan mergePlan) (indexes []int, heldCopies []heldCopyChange) {

	survivor, absorbed := plan.survivor, plan.absorbed.Sources
	survivorSources := len(survivor.Sources)
	collapsed := make(map[int]bool, len(absorbed))
	indexes = make([]int, len(absorbed))
	setCombinedState := func(dst, survivorCopy, absorbedCopy *SourceInfo) {

		state, change := decideCombinedImageChangeState(survivorCopy, absorbedCopy, plan.scenario)
		dst.ImageChangeState = state

		if change.survivorLost || change.absorbedKept {
			heldCopies = append(heldCopies, change)
		}
	}

	for a, source := range absorbed {

		remapped := make([]bson.ObjectID, 0, len(source.AttributedTo))
		seen := make(map[bson.ObjectID]bool, len(source.AttributedTo))
		for _, id := range source.AttributedTo {

			kept, mapped := plan.idMap[id]
			if !mapped {
				kept = id //not an absorbed image; checkAttribution rejects the result
			}

			if !seen[kept] {
				seen[kept] = true
				remapped = append(remapped, kept)
			}
		}
		source.AttributedTo = remapped

		index := -1
		for i := range survivor.Sources {
			if SameSource(survivor.Sources[i], source) {
				index = i
				break
			}
		}

		if index == -1 {
			source.Tags = nil
			setCombinedState(&source, nil, &source)
			survivor.Sources = append(survivor.Sources, source)
			indexes[a] = len(survivor.Sources) - 1
			continue
		}

		survivorBefore := survivor.Sources[index]
		winner, loser := survivorBefore, source
		if doesIncomingSourceInfoWin(survivorBefore, source) {
			winner, loser = source, survivorBefore
			applySourceMetadata(survivor, index, source)
		}

		survivor.Sources[index].AttributedTo = mergeAttribution(loser.AttributedTo, winner.AttributedTo)
		collapseMergedSourceBookkeeping(&survivor.Sources[index], winner, loser)
		setCombinedState(&survivor.Sources[index], &survivorBefore, &source)
		collapsed[index] = true
		indexes[a] = index
	}

	for i := range survivorSources {
		if !collapsed[i] {
			setCombinedState(&survivor.Sources[i], &survivor.Sources[i], nil)
		}
	}

	deriveAuthors(survivor)
	return indexes, heldCopies
}

// doesIncomingSourceInfoWin reports whether incoming, an absorbed set's or an
// import's copy of stored's source, wins over stored. An untracked copy loses to
// a tracked one. Two untracked copies compare dates with compareSourceDates; two
// tracked ones compare them as stored, so a day-only date beats an exact time
// earlier than 00:17 on its day. An import's copy has no LastAppliedUpdate, so
// it loses a Date tie to an applied stored copy.
func doesIncomingSourceInfoWin(stored, incoming SourceInfo) bool {

	if stored.Untracked != incoming.Untracked {
		return stored.Untracked
	}

	dateOrder := incoming.Date.Compare(stored.Date)
	if stored.Untracked {
		dateOrder = compareSourceDates(incoming.Date, stored.Date)
	}

	if dateOrder != 0 {
		return dateOrder > 0
	}

	if !incoming.LastAppliedUpdate.Equal(stored.LastAppliedUpdate) {
		return incoming.LastAppliedUpdate.After(stored.LastAppliedUpdate)
	}
	return true
}

// collapseMergedSourceBookkeeping sets kept's Date and bookkeeping from two
// copies of one source. winner must be the copy doesIncomingSourceInfoWin
// picked. When applySourceMetadata also runs, it must run first, since both set
// Date.
func collapseMergedSourceBookkeeping(kept *SourceInfo, winner, loser SourceInfo) {

	kept.Date = mergeSourceDate(loser.Date, winner.Date)
	kept.LastChecked = winner.LastChecked
	kept.Untracked = winner.Untracked && loser.Untracked

	// a missing mark stays unless a tracked copy that isn't missing contradicts it: an untracked copy never checked the source
	seenAtSource := (!winner.SourceMissing && !winner.Untracked) || (!loser.SourceMissing && !loser.Untracked)
	kept.SourceMissing = (winner.SourceMissing || loser.SourceMissing) && !seenAtSource

	kept.LastImageUpdate = winner.LastImageUpdate
	if loser.LastImageUpdate.After(kept.LastImageUpdate) {
		kept.LastImageUpdate = loser.LastImageUpdate
	}

	kept.LastAppliedUpdate = winner.LastAppliedUpdate
	if loser.LastAppliedUpdate.After(kept.LastAppliedUpdate) {
		kept.LastAppliedUpdate = loser.LastAppliedUpdate
	}
}

// decideCombinedImageChangeState returns one source's image-change state after a
// combine: the kept copy's, the absorbed set's in an addition and the survivor's
// in a less or duplicate. A nil copy (a set without the source) and any other
// scenario, such as a manual merge's zero one, give none. change says which held
// copy lost or kept its hold; neither flag is set when no hold was affected.
func decideCombinedImageChangeState(survivor, absorbed *SourceInfo, scenario mergeScenario) (ImageChangeState, heldCopyChange) {

	var kept *SourceInfo
	switch scenario {
	case scenarioAddition:
		kept = absorbed
	case scenarioLess, scenarioDuplicate:
		kept = survivor
	}

	var change heldCopyChange
	if survivor != nil {
		change.service, change.sourceID = survivor.Name, survivor.SourceID
		change.survivorLost = survivor.ImageChangeState != ImageChangeNone && kept != survivor
	}

	if absorbed != nil {
		change.service, change.sourceID = absorbed.Name, absorbed.SourceID
		change.absorbedKept = absorbed.ImageChangeState != ImageChangeNone && kept == absorbed
	}

	if kept == nil {
		return ImageChangeNone, change
	}
	return kept.ImageChangeState, change
}

// mergeSetFields takes absorbed's set-level fields into survivor: an empty Itype
// or Other filled, and the earlier date_added kept.
func mergeSetFields(survivor, absorbed *ImageSetMongo) {

	if survivor.Itype == "" {
		survivor.Itype = absorbed.Itype
	}

	if survivor.Other == "" {
		survivor.Other = absorbed.Other
	}

	if !absorbed.DateAdded.IsZero() && absorbed.DateAdded.Before(survivor.DateAdded) {
		survivor.DateAdded = absorbed.DateAdded
	}
}
