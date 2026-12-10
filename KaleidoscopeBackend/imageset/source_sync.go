package imageset

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ErrSourceNotStored is returned by the source writers below when none of the
// user's sets holds the source.
var ErrSourceNotStored = errors.New("source not stored")

// ErrSetChangedDuringSync is a set's result error when its copy needs a page the
// caller didn't fetch, as for a set that changed after the pre-lock check read
// it. Nothing is written, so the next sync checks it again.
var ErrSetChangedDuringSync = errors.New("the set changed during the sync")

// SourceWriteKind is the per-set step a SourceWriteResult comes from; for a
// failed result, the write it attempted.
type SourceWriteKind string

const (
	SourceHeldStamp      SourceWriteKind = "held stamp"
	SourceMetadataUpdate SourceWriteKind = "metadata update"
	SourceReorder        SourceWriteKind = "reorder"
	SourceRemoval        SourceWriteKind = "removal"
	SourceAttribution    SourceWriteKind = "attribution"
	SourceInsert         SourceWriteKind = "insert"
	SourcePendingFlip    SourceWriteKind = "pending flip"
	SourceMissingMark    SourceWriteKind = "missing mark"
	SourceUntrackedMark  SourceWriteKind = "untracked mark"
	SourceImageCheck     SourceWriteKind = "image check" //a check that couldn't decide, so nothing was written
	SourceReread         SourceWriteKind = "re-read"     //a failed re-read of the set before its write
)

// SourceWriteResult is one set's outcome from a by-source writer, whose own
// error covers the whole call; each writer says what Changed means for it.
type SourceWriteResult struct {
	SetID   bson.ObjectID
	Kind    SourceWriteKind
	Changed bool
	Held    ImageChangeState          //the copy's state when a hold kept the write from applying; none otherwise
	Merged  []notification.ItemResult //localMergeFlow's items after an insert, each naming its own set
	Err     error
}

// writeEachSetHoldingSource holds the user's set lock (lockUserSetsOrPause) and
// calls write on every set holding the source, oldest first, with the source's
// index, carrying on after a set whose write failed. Each set is re-read just
// before its turn: one that's gone or no longer holds the source is skipped, and
// a failed re-read is that set's SourceReread result.
func writeEachSetHoldingSource(ctx context.Context, userID, name, sourceID string, write func(set *ImageSetMongo, index int) SourceWriteResult) ([]SourceWriteResult, error) {

	unlock, err := lockUserSetsOrPause(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	ids, err := findSetIDsWithSource(userID, name, sourceID)
	if err != nil {
		return nil, err
	}

	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: %s/%s", ErrSourceNotStored, name, sourceID)
	}

	key := SourceInfo{Name: name, SourceID: sourceID}
	results := make([]SourceWriteResult, 0, len(ids))
	for _, id := range ids {

		sets, err := loadOwnedSets(userID, []bson.ObjectID{id})
		if err != nil {
			results = append(results, SourceWriteResult{SetID: id, Kind: SourceReread, Err: err})
			continue
		}

		if len(sets) == 0 {
			continue
		}

		index := slices.IndexFunc(sets[0].Sources, func(src SourceInfo) bool { return SameSource(src, key) })
		if index < 0 {
			continue
		}
		results = append(results, write(&sets[0], index))
	}
	return results, nil
}

// stampHeldSourceInSet is a sync update's whole write to a copy whose
// image-change state holds it (pending or declined): only LastChecked is set.
// The caller holds the user's set lock.
func stampHeldSourceInSet(set *ImageSetMongo, index int, checkedAt time.Time) SourceWriteResult {

	src := &set.Sources[index]
	result := SourceWriteResult{SetID: set.ID, Kind: SourceHeldStamp, Held: src.ImageChangeState}

	src.LastChecked = checkedAt
	fields := bson.M{fmt.Sprintf("sources.%d.last_checked", index): checkedAt}
	result.Err = updateSourceFields(set, index, result.Held, fields)
	return result
}

// ApplySourceUpdate writes the service's version of a source, newSrc, to every
// set holding it (writeEachSetHoldingSource), each set getting the outcome its
// own copy calls for (applySourceUpdateInSet). Only metadata is read from
// newSrc. pages are the previews and originals the sync fetched; with nil, a
// copy that needs the image check is skipped with ErrSetChangedDuringSync.
func ApplySourceUpdate(ctx context.Context, userID string, newSrc SourceInfo, pages *FetchedPages, checkedAt time.Time) ([]SourceWriteResult, error) {
	return writeEachSetHoldingSource(ctx, userID, newSrc.Name, newSrc.SourceID, func(set *ImageSetMongo, index int) SourceWriteResult {
		return applySourceUpdateInSet(set, index, newSrc, pages, checkedAt)
	})
}

// applySourceUpdateInSet gives the copy at set.Sources[index] its outcome. A
// copy that needs no image check (NeedsImageCheck) gets the metadata update,
// which only stamps a held one; any other is checked (checkSourceImages) and
// then flipped to pending, gets its new pages inserted (insertSourcePagesInSet)
// with localMergeFlow run on the set afterwards, or has its attribution
// rewritten along with the metadata. A rewrite the set's attribution check
// rejects writes nothing. The caller holds the user's set lock.
func applySourceUpdateInSet(set *ImageSetMongo, index int, newSrc SourceInfo, pages *FetchedPages, checkedAt time.Time) SourceWriteResult {

	if !NeedsImageCheck(set.Sources[index], newSrc.Date) {
		return applySourceMetadataUpdateInSet(set, index, newSrc, checkedAt)
	}

	if pages == nil {
		return SourceWriteResult{SetID: set.ID, Kind: SourceImageCheck, Err: ErrSetChangedDuringSync}
	}

	check := checkSourceImages(set, index, *pages)
	switch {
	case len(check.needsOriginals) > 0:
		return SourceWriteResult{SetID: set.ID, Kind: SourceImageCheck, Err: ErrSetChangedDuringSync}
	case check.kind == SourcePendingFlip:
		return markSourcePendingImageChangeInSet(set, index, checkedAt)
	case check.kind == SourceInsert:
		result := insertSourcePagesInSet(set, index, newSrc, check.matched, pages.Originals, checkedAt)
		if result.Err == nil {
			result.Merged = mergeSetAfterSourceInsert(set, index)
		}
		return result
	}

	set.Sources[index].AttributedTo = check.attribution
	if err := set.checkAttribution(); err != nil {
		return SourceWriteResult{SetID: set.ID, Kind: check.kind, Err: err}
	}

	result := applySourceMetadataUpdateInSet(set, index, newSrc, checkedAt)
	result.Kind, result.Changed = check.kind, result.Err == nil
	return result
}

// insertSourcePagesInSet inserts the service's new pages, the zero entries of
// matched, into set where an import's addition would place them, attributes the
// copy at set.Sources[index] to every page in the service's order, resets the
// set's held copies and applies newSrc's metadata, in one guarded write
// (saveMergedSet); once it lands, the reset copies' notifications are
// invalidated. originals holds each new page's fetched original. A failure
// leaves the set as it was, unless the write may have landed
// (isWritePossibleFromError): its files and counts are then kept. The caller holds
// the user's set lock.
func insertSourcePagesInSet(set *ImageSetMongo, index int, newSrc SourceInfo, matched []bson.ObjectID, originals map[int]PreparedImage, checkedAt time.Time) SourceWriteResult {

	result := SourceWriteResult{SetID: set.ID, Kind: SourceInsert}
	before := slices.Clone(set.Image)

	//one entry per page, as the planning indexes them; only the new pages' are read
	prepared := make([]PreparedImage, len(matched))
	match := mergeCandidate{set: set, scenario: scenarioAddition, exactOf: make([][]bson.ObjectID, len(matched))}
	for i, id := range matched {

		if id.IsZero() {
			prepared[i] = originals[i]
		} else {
			match.exactOf[i] = []bson.ObjectID{id}
		}
	}

	keeperOf, added := planImagesToMerge(prepared, match)
	set.Image = placeMergedImages(set.Image, match, keeperOf, added)
	set.Sources[index].AttributedTo = mergeAttribution(set.Sources[index].AttributedTo, findMergedAttributionImageIDs(match, keeperOf, added))
	reset := resetHeldSourceCopies(set)

	if result.Err = set.checkAttribution(); result.Err != nil {
		return result
	}

	// Until the write lands or may have landed, a failure removes the new files and the counts recorded so far.
	committed := false
	var counted TagCountChange
	defer func() {
		if !committed {
			undoImageInsert(set, added, counted)
		}
	}()

	if _, counted, result.Err = applySourceMetadataAndTags(set, index, newSrc, checkedAt); result.Err != nil {
		return result
	}

	toWrite := make(map[bson.ObjectID]PreparedImage, len(added))
	for i, info := range added {
		toWrite[info.ID] = prepared[i]
	}

	if result.Err = writePreparedImages(set, toWrite); result.Err != nil {
		return result
	}

	set.Sources[index].LastImageUpdate, set.Sources[index].LastAppliedUpdate = checkedAt, checkedAt
	if result.Err = saveMergedSet(set, before); result.Err != nil {
		committed = isWritePossibleFromError(result.Err) //the stored set may list the new files
		return result
	}

	committed = true
	refreshUntagged(set.KscopeUserId)

	var carried carriedNotifications
	for _, change := range reset {
		carried.dropLocation(change.makeKey(set.ID))
	}
	carried.settle(set.KscopeUserId)

	result.Changed = true
	return result
}

// mergeSetAfterSourceInsert runs localMergeFlow on set, which just gained pages
// from its copy at set.Sources[index], and returns the flow's items. The caller
// holds the user's set lock.
func mergeSetAfterSourceInsert(set *ImageSetMongo, index int) []notification.ItemResult {

	return localMergeFlow(set.KscopeUserId, set.Sources[index].SourceID, set.ID)
}

// applySourceMetadataUpdateInSet updates the copy at set.Sources[index] with
// newSrc's metadata and tags (see applySourceMetadata for which fields and
// when), writing the copy as the caller left it, AttributedTo included. Images
// are never touched, so the caller must have found them unchanged. A copy held
// by its image-change state is only stamped (stampHeldSourceInSet). Changed
// reports whether data from the source changed, which also stamps
// LastAppliedUpdate, or whether the copy was marked missing, which doesn't. The
// caller holds the user's set lock.
func applySourceMetadataUpdateInSet(set *ImageSetMongo, index int, newSrc SourceInfo, checkedAt time.Time) SourceWriteResult {

	if set.Sources[index].ImageChangeState != ImageChangeNone {
		return stampHeldSourceInSet(set, index, checkedAt)
	}

	userID := set.KscopeUserId
	before := set.Sources[index]
	// ProcessSourceTags edits tags in place, so the copy needs its own slice.
	before.Tags = slices.Clone(before.Tags)

	fields, counted, err := applySourceMetadataAndTags(set, index, newSrc, checkedAt)
	if err != nil {
		return SourceWriteResult{SetID: set.ID, Kind: SourceMetadataUpdate, Err: err}
	}

	changed := sourceDataChanged(before, set.Sources[index])
	if changed {
		set.Sources[index].LastAppliedUpdate = checkedAt
	}

	fields[fmt.Sprintf("sources.%d", index)] = set.Sources[index]
	maps.Copy(fields, tagFields(set))

	if err := updateSourceFields(set, index, ImageChangeNone, fields); err != nil {
		return SourceWriteResult{SetID: set.ID, Kind: SourceMetadataUpdate, Err: errors.Join(err, Tagger.UndoTagCounts(userID, counted))}
	}
	return SourceWriteResult{SetID: set.ID, Kind: SourceMetadataUpdate, Changed: changed || before.SourceMissing}
}

// applySourceMetadataAndTags applies newSrc's metadata (applySourceMetadata) and
// tags (ProcessSourceTags) to the copy at set.Sources[index] in memory, as a sync
// saw it at checkedAt, and clears SourceMissing and Untracked. It returns the
// set-level fields applySourceMetadata changed and the tag counts recorded,
// which the caller undoes if its write fails. The caller holds the user's set
// lock.
func applySourceMetadataAndTags(set *ImageSetMongo, index int, newSrc SourceInfo, checkedAt time.Time) (fields bson.M, counted TagCountChange, err error) {

	fields = applySourceMetadata(set, index, newSrc)

	// Must precede ProcessSourceTags: its system-tag recompute reads
	// SourceMissing and Untracked.
	set.Sources[index].LastChecked = checkedAt
	set.Sources[index].SourceMissing = false
	set.Sources[index].Untracked = false

	if counted, err = Tagger.ProcessSourceTags(set.KscopeUserId, set, index, newSrc.Tags); err != nil {
		return nil, TagCountChange{}, fmt.Errorf("processing source tags: %w", err)
	}
	return fields, counted, nil
}

// applySourceMetadata copies newSrc's non-empty title, description, known author
// and author id onto set.Sources[index]; an empty value never overwrites. The date
// follows mergeSourceDate. The set's Title follows only while it still equals the
// source's old title, Authors are re-derived from the sources, and the set's
// Description is never touched. Returns the set-level fields it changed.
func applySourceMetadata(set *ImageSetMongo, index int, newSrc SourceInfo) bson.M {
	old := set.Sources[index]
	src := &set.Sources[index]
	fields := bson.M{}

	if newSrc.Title != "" && newSrc.Title != old.Title {
		if set.Title == old.Title {
			set.Title = newSrc.Title
			fields["title"] = set.Title
		}
		src.Title = newSrc.Title
	}
	if newSrc.Description != "" && newSrc.Description != old.Description {
		UpdateSourceDescription(set, index, newSrc.Description)
	}
	if authorKnown(newSrc.SourceAuthor) {
		src.SourceAuthor = newSrc.SourceAuthor
	}
	if deriveAuthors(set) {
		fields["authors"] = set.Authors
	}
	if newSrc.AuthorID != "" {
		src.AuthorID = newSrc.AuthorID
	}
	src.Date = mergeSourceDate(old.Date, newSrc.Date)
	return fields
}

// sourceDataChanged reports whether after differs from before in a field the
// source supplies. Bookkeeping such as LastChecked, SourceMissing and Untracked
// is ignored.
func sourceDataChanged(before, after SourceInfo) bool {
	return before.Title != after.Title ||
		before.Description != after.Description ||
		before.SourceAuthor != after.SourceAuthor ||
		before.AuthorID != after.AuthorID ||
		!before.Date.Equal(after.Date) ||
		!slices.Equal(before.Tags, after.Tags)
}

// markSourcePendingImageChangeInSet records that the source's images no longer
// match the copy at set.Sources[index], writing no image or metadata change:
// Date is left alone, so a later sync still sees the source's move. A copy
// already pending or declined is only stamped (stampHeldSourceInSet). The
// pending-update notification is published only once the flip's write has
// landed; a failed publish is only logged, since PublishMissingPendingUpdates
// sends it at the next startup. The caller holds the user's set lock.
func markSourcePendingImageChangeInSet(set *ImageSetMongo, index int, checkedAt time.Time) SourceWriteResult {

	if set.Sources[index].ImageChangeState != ImageChangeNone {
		return stampHeldSourceInSet(set, index, checkedAt)
	}

	userID := set.KscopeUserId
	before := set.Sources[index]
	set.Sources[index].ImageChangeState = ImageChangePending
	set.Sources[index].SourceMissing = false
	set.Sources[index].LastChecked = checkedAt

	p := fmt.Sprintf("sources.%d.", index)
	fields := bson.M{
		p + "image_change_state": ImageChangePending,
		p + "source_missing":     false,
		p + "last_checked":       checkedAt,
	}

	if err := updateSourceFieldsAndSystemTags(set, index, before, ImageChangeNone, fields); err != nil {
		return SourceWriteResult{SetID: set.ID, Kind: SourcePendingFlip, Err: err}
	}

	pending := newPendingImageUpdate(set, index)
	if err := notification.Publish(userID, pending); err != nil {
		log.Printf("------ Warning: %s/%s in set %s is pending, but its notification wasn't published (sent at the next startup): %s ------", pending.Service, pending.SourceID, set.ID.Hex(), err)
	}
	return SourceWriteResult{SetID: set.ID, Kind: SourcePendingFlip, Changed: true}
}

// newPendingImageUpdate is the pending-update notification for the copy at
// set.Sources[index].
func newPendingImageUpdate(set *ImageSetMongo, index int) notification.PendingImageUpdate {
	return notification.PendingImageUpdate{PendingUpdateKey: makePendingUpdateKey(set, index)}
}

// makePendingUpdateKey returns the pending-update key of the copy at
// set.Sources[index].
func makePendingUpdateKey(set *ImageSetMongo, index int) notification.PendingUpdateKey {
	src := set.Sources[index]
	return notification.PendingUpdateKey{SetID: set.ID, Service: src.Name, SourceID: src.SourceID}
}

// MarkSourceMissing records, in every set holding the source (through
// writeEachSetHoldingSource), that the source could no longer be fetched. Any
// prior image-change state is reset to none along with it: there's no source
// left to update the images from, so an unresolved change can no longer be
// completed. untracked is written as each copy's Untracked: false for a work the
// service still lists, true for one it no longer does. A result's Changed
// reports whether this call flipped that set's SourceMissing.
func MarkSourceMissing(ctx context.Context, userID, name, sourceID string, untracked bool, checkedAt time.Time) ([]SourceWriteResult, error) {
	return writeEachSetHoldingSource(ctx, userID, name, sourceID, func(set *ImageSetMongo, index int) SourceWriteResult {
		return markSourceMissingInSet(set, index, untracked, checkedAt)
	})
}

// markSourceMissingInSet is MarkSourceMissing for the copy at
// set.Sources[index]. The caller holds the user's set lock.
func markSourceMissingInSet(set *ImageSetMongo, index int, untracked bool, checkedAt time.Time) SourceWriteResult {

	before := set.Sources[index]
	stateRead := before.ImageChangeState
	set.Sources[index].SourceMissing = true
	set.Sources[index].ImageChangeState = ImageChangeNone
	set.Sources[index].LastChecked = checkedAt
	set.Sources[index].Untracked = untracked

	p := fmt.Sprintf("sources.%d.", index)
	fields := bson.M{
		p + "source_missing":     true,
		p + "image_change_state": ImageChangeNone,
		p + "last_checked":       checkedAt,
		p + "untracked":          untracked,
	}

	if err := updateSourceFieldsAndSystemTags(set, index, before, stateRead, fields); err != nil {
		return SourceWriteResult{SetID: set.ID, Kind: SourceMissingMark, Err: err}
	}
	return SourceWriteResult{SetID: set.ID, Kind: SourceMissingMark, Changed: !before.SourceMissing}
}

// MarkSourceUntracked flags the source untracked in every set holding it
// (through writeEachSetHoldingSource), for a work that still exists but that
// its service no longer syncs. The image-change state is left alone. A result's
// Changed reports whether this call flipped that set's Untracked.
func MarkSourceUntracked(ctx context.Context, userID, name, sourceID string, checkedAt time.Time) ([]SourceWriteResult, error) {
	return writeEachSetHoldingSource(ctx, userID, name, sourceID, func(set *ImageSetMongo, index int) SourceWriteResult {
		return markSourceUntrackedInSet(set, index, checkedAt)
	})
}

// markSourceUntrackedInSet is MarkSourceUntracked for the copy at
// set.Sources[index]. The caller holds the user's set lock.
func markSourceUntrackedInSet(set *ImageSetMongo, index int, checkedAt time.Time) SourceWriteResult {

	before := set.Sources[index]
	set.Sources[index].Untracked = true
	set.Sources[index].LastChecked = checkedAt

	p := fmt.Sprintf("sources.%d.", index)
	fields := bson.M{
		p + "untracked":    true,
		p + "last_checked": checkedAt,
	}

	if err := updateSourceFieldsAndSystemTags(set, index, before, before.ImageChangeState, fields); err != nil {
		return SourceWriteResult{SetID: set.ID, Kind: SourceUntrackedMark, Err: err}
	}
	return SourceWriteResult{SetID: set.ID, Kind: SourceUntrackedMark, Changed: !before.Untracked}
}

// ResetPendingImageChanges is for a disconnected service: it sets every pending
// copy of userID's sources named service back to none (declined ones are kept),
// then invalidates the user's pending updates for that service still pending.
// Holds LockUserSets, so no copy flips between the two writes.
func ResetPendingImageChanges(ctx context.Context, userID, service string) error {

	defer LockUserSets(userID)()
	if err := resetPendingSourceCopies(ctx, userID, service); err != nil {
		return err
	}
	return notification.InvalidatePendingImageUpdates(ctx, userID, service)
}

// updateSourceFieldsAndSystemTags writes fields to the copy at
// set.Sources[index] through updateSourceFields, guarded on stateRead. When the
// copy's SourceMissing or Untracked differs from before, the set's system tags
// are recomputed first and written in the same update, and a failed write
// undoes their counts. The caller holds the user's set lock.
func updateSourceFieldsAndSystemTags(set *ImageSetMongo, index int, before SourceInfo, stateRead ImageChangeState, fields bson.M) error {

	var counted TagCountChange
	after := set.Sources[index]
	if before.SourceMissing != after.SourceMissing || before.Untracked != after.Untracked {

		var err error
		if counted, err = Tagger.RecomputeSystemTags(set.KscopeUserId, set); err != nil {
			return fmt.Errorf("computing system tags: %w", err)
		}
		maps.Copy(fields, tagFields(set))
	}

	if err := updateSourceFields(set, index, stateRead, fields); err != nil {
		return errors.Join(err, Tagger.UndoTagCounts(set.KscopeUserId, counted))
	}
	return nil
}

// MarkSourcesChecked sets LastChecked to checkedAt on every stored copy of the
// sources named name with sourceIDs, holding the user's set lock
// (lockUserSetsOrPause), for sources a sync pass looked at and had nothing to
// write for.
func MarkSourcesChecked(ctx context.Context, userID, name string, sourceIDs []string, checkedAt time.Time) error {

	if len(sourceIDs) == 0 {
		return nil
	}

	unlock, err := lockUserSetsOrPause(ctx, userID)
	if err != nil {
		return err
	}
	defer unlock()
	return bumpSourcesLastChecked(userID, name, sourceIDs, checkedAt)
}
