package imageset

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/authutil"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"regexp"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var Collection *mongo.Collection

// EnsureIndexes creates the indexes used to find image sets by owner plus
// a source (sync's page lookup and by-source writers), source tag or
// AutoTag (tagging.applyAutoTagToSets' candidate query), and the indexes
// search's own pipeline relies on: the default newest-first sort (with an _id
// tie-breaker for determinism), and tags/authors membership lookups. The
// partial index holds only sets with a pending source, for
// PublishMissingPendingUpdates. Idempotent, safe to call on every startup.
func EnsureIndexes(ctx context.Context) error {
	_, err := Collection.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "kscope_userid", Value: 1}, {Key: "sources.name", Value: 1}, {Key: "sources.source_id", Value: 1}}},
		{
			Keys:    bson.D{{Key: "sources.image_change_state", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{"sources.image_change_state": ImageChangePending}),
		},
		{Keys: bson.D{{Key: "kscope_userid", Value: 1}, {Key: "sources.tags.default", Value: 1}}},
		{Keys: bson.D{{Key: "kscope_userid", Value: 1}, {Key: "autotags", Value: 1}}},
		{Keys: bson.D{{Key: "kscope_userid", Value: 1}, {Key: "date_added", Value: -1}, {Key: "_id", Value: -1}}},
		{Keys: bson.D{{Key: "kscope_userid", Value: 1}, {Key: "tags", Value: 1}}},
		{Keys: bson.D{{Key: "kscope_userid", Value: 1}, {Key: "authors", Value: 1}}},
	})
	return err
}

// updateSourceFields writes fields in one update that only lands if
// Sources[index] still holds the same source (by name and source_id) with its
// image-change state still stateRead; otherwise it returns an error. The caller
// holds the user's set lock, so the check is a backstop against a writer that
// doesn't. Keys in fields are full paths, e.g. "sources.2.last_checked". A
// write that includes "tags" refreshes the owner's Untagged count afterwards.
func updateSourceFields(set *ImageSetMongo, index int, stateRead ImageChangeState, fields bson.M) error {
	src := set.Sources[index]
	prefix := fmt.Sprintf("sources.%d.", index)

	var stateMatch any = stateRead
	if stateRead == ImageChangeNone {
		// none is stored absent or as "". Not a null match: on a path like sources.1.x that matches every document.
		stateMatch = bson.M{"$nin": bson.A{ImageChangePending, ImageChangeDeclined}}
	}

	filter := bson.M{
		"_id":                         set.ID,
		prefix + "name":               src.Name,
		prefix + "source_id":          src.SourceID,
		prefix + "image_change_state": stateMatch,
	}
	result, err := Collection.UpdateOne(context.Background(), filter, bson.M{"$set": fields})
	if err != nil {
		return fmt.Errorf("updating image set source: %w", err)
	}
	if result.MatchedCount == 0 {
		return fmt.Errorf("update matched no image set with source %s/%s at index %d", src.Name, src.SourceID, index)
	}
	if _, tagsChanged := fields["tags"]; tagsChanged {
		refreshUntagged(set.KscopeUserId)
	}
	return nil
}

// bumpSourcesLastChecked sets last_checked to checkedAt on userID's sources named
// name with one of sourceIDs, in every set holding them. The caller holds the
// user's set lock.
func bumpSourcesLastChecked(userID, name string, sourceIDs []string, checkedAt time.Time) error {

	match := bson.M{
		"name":      name,
		"source_id": bson.M{"$in": sourceIDs},
	}
	filter := bson.M{"kscope_userid": userID, "sources": bson.M{"$elemMatch": match}}

	arrayFilter := bson.M{
		"s.name":      name,
		"s.source_id": bson.M{"$in": sourceIDs},
	}
	update := bson.M{"$set": bson.M{"sources.$[s].last_checked": checkedAt}}

	opts := options.UpdateMany().SetArrayFilters([]any{arrayFilter})
	if _, err := Collection.UpdateMany(context.Background(), filter, update, opts); err != nil {
		return fmt.Errorf("bumping sources' last checked time: %w", err)
	}
	return nil
}

// resetPendingSourceCopies sets every pending copy of userID's sources named
// name back to none, leaving the rest of each copy alone. The caller holds the
// user's set lock.
func resetPendingSourceCopies(ctx context.Context, userID, name string) error {

	//the top-level state term lets the partial index on sources.image_change_state serve it
	filter := bson.M{
		"kscope_userid":              userID,
		"sources.image_change_state": ImageChangePending,
		"sources":                    bson.M{"$elemMatch": bson.M{"name": name, "image_change_state": ImageChangePending}},
	}

	arrayFilter := bson.M{"s.name": name, "s.image_change_state": ImageChangePending}
	update := bson.M{"$set": bson.M{"sources.$[s].image_change_state": ImageChangeNone}}

	opts := options.UpdateMany().SetArrayFilters([]any{arrayFilter})
	if _, err := Collection.UpdateMany(ctx, filter, update, opts); err != nil {
		return fmt.Errorf("resetting pending %s copies: %w", name, err)
	}
	return nil
}

// refreshUntagged recounts userID's Untagged tag after a write that changed
// tags. The write has already landed, so a failure is only logged.
func refreshUntagged(userID string) {
	if err := Tagger.RefreshUntaggedCount(userID); err != nil {
		log.Printf("------ Warning: refreshing untagged count for user [%s]: %s ------", userID, err)
	}
}

// tagFields never writes autotags as null: $addToSet/$pull elsewhere reject it.
func tagFields(set *ImageSetMongo) bson.M {
	autoTags := set.AutoTags
	if autoTags == nil {
		autoTags = []bson.ObjectID{}
	}
	return bson.M{"autotags": autoTags, "tags": set.Tags}
}

// recordGeneratedFile sets field to filename on the set matched by filter and
// reports whether a set matched. Matched but unchanged still counts: a
// concurrent request recorded the same name.
func recordGeneratedFile(filter bson.M, field, filename string) (matched bool, err error) {
	result, err := Collection.UpdateOne(context.Background(), filter, bson.M{"$set": bson.M{field: filename}})
	if err != nil {
		return false, fmt.Errorf("recording %s %s: %w", field, filename, err)
	}
	return result.MatchedCount > 0, nil
}

// EmptyTagsFilter matches image sets whose tags field is null, missing or [].
func EmptyTagsFilter() bson.M {
	return bson.M{"tags": bson.M{"$in": bson.A{nil, bson.A{}}}}
}

// UpdateTagTranslations applies EN to every image set (userID's own) with a
// source named sourceName carrying a tag matching each entry's Default
// (case/whitespace-insensitive, same identity NormalizeTagText defines),
// wherever the stored EN currently differs. One BulkWrite for the batch. The
// caller holds LockUserSets (it runs inside ProcessSourceTags).
func UpdateTagTranslations(userID, sourceName string, tags []SourceTag) error {
	if len(tags) == 0 {
		return nil
	}
	models := make([]mongo.WriteModel, 0, len(tags))
	for _, t := range tags {
		pattern := "^" + regexp.QuoteMeta(strings.TrimSpace(t.Default)) + "$"
		matchesTag := bson.M{"default": bson.M{"$regex": pattern, "$options": "i"}, "en": bson.M{"$ne": t.EN}}
		filter := bson.M{
			"kscope_userid": userID,
			"sources":       bson.M{"$elemMatch": bson.M{"name": sourceName, "tags": bson.M{"$elemMatch": matchesTag}}},
		}
		update := bson.M{"$set": bson.M{"sources.$[src].tags.$[tag].en": t.EN}}
		arrayFilters := []any{
			bson.M{"src.name": sourceName},
			bson.M{"tag.default": bson.M{"$regex": pattern, "$options": "i"}, "tag.en": bson.M{"$ne": t.EN}},
		}
		models = append(models, mongo.NewUpdateManyModel().SetFilter(filter).SetUpdate(update).SetArrayFilters(arrayFilters))
	}
	_, err := Collection.BulkWrite(context.Background(), models)
	return err
}

// ErrAccessDenied is returned by GetFromID when a non-admin user requests an
// image set they do not own. Callers map it to HTTP 403. Invalid-id and
// not-found failures are reported with bson.ErrInvalidHex and
// mongo.ErrNoDocuments; test for any of these with errors.Is.
var ErrAccessDenied = errors.New("access denied")

type SearchParams struct {
	PageCount  int    `json:"page_count"`  //number of images to return
	SkipCount  int    `json:"skip_count"`  //What page to return
	RandomSeed string `json:"random_seed"` //still unused - no random-order sort exists yet

	Words   []string `json:"words"`   //bare terms with no recognized prefix
	Tags    []string `json:"tags"`    //from tag: prefix - names/partial names, resolved to AutoTag ids per term
	Titles  []string `json:"titles"`  //from title: prefix
	Authors []string `json:"authors"` //from author: prefix
	Sources []string `json:"sources"` //from source: prefix

	SearchTags    bool `json:"searchTags"` //gates bare-word-vs-tag matching only, never explicit tag: terms
	SearchTitles  bool `json:"searchTitles"`
	SearchAuthors bool `json:"searchAuthors"`
	SearchSources bool `json:"searchSources"`

	FromDate string `json:"fromDate"`
	ToDate   string `json:"toDate"`

	FromDateParsed *time.Time `json:"-"` //set by FilterForImageSets after validating FromDate
	ToDateParsed   *time.Time `json:"-"`

	User string `json:"-"`

	//TODO: type, image count,
}

// Validates user credentials
func GetFromID(usr string, id ...string) ([]ImageSetMongo, error) {

	var IdBson []bson.ObjectID

	for _, item := range id {
		ObjId, err := bson.ObjectIDFromHex(item)
		if err != nil {
			// ObjectIDFromHex returns bson.ErrInvalidHex or a raw hex error
			// depending on the input; normalize onto ErrInvalidHex so callers
			// can classify any bad id with errors.Is.
			return nil, fmt.Errorf("%w: %q", bson.ErrInvalidHex, item)
		}
		IdBson = append(IdBson, ObjId)
	}

	var iSets []ImageSetMongo

	for _, ObjId := range IdBson {
		// declared per pass: Decode reuses a struct's slice memory, which would be shared with earlier results
		var entry ImageSetMongo
		err := Collection.FindOne(context.Background(), bson.D{{"_id", ObjId}}).Decode(&entry)
		if err != nil {
			// mongo.ErrNoDocuments stays matchable through the wrap so callers
			// can tell a missing set (404) from a real DB error (500).
			log.Printf("failed to query image set %s: %v", ObjId.Hex(), err)
			return nil, fmt.Errorf("querying image set %s: %w", ObjId.Hex(), err)
		}
		//check access
		if entry.KscopeUserId != usr && entry.KscopeUserId != "" {
			//if denied  and not admin, error
			if !authutil.IsAdmin(usr) {
				log.Printf("User access denied: user %s, accessing %s", usr, ObjId.Hex())
				return nil, fmt.Errorf("%w: image set %s", ErrAccessDenied, ObjId.Hex())
			}
		}

		iSets = append(iSets, entry)
	}
	if len(iSets) == 0 {
		return nil, mongo.ErrNoDocuments
	}

	return iSets, nil
}

// ownedFilter matches the image sets in ids, restricted to userID's own sets
// unless admin is set.
func ownedFilter(ids []bson.ObjectID, userID string, admin bool) bson.M {
	filter := bson.M{"_id": bson.M{"$in": ids}}
	if !admin {
		filter["kscope_userid"] = userID
	}
	return filter
}

// DeleteImageSetInDB deletes the set, its image files and its recorded tag
// counts, holding LockUserSets. Non-admins can only delete their own sets; a
// set that is missing or not theirs returns mongo.ErrNoDocuments either way.
// Files go first, so a failed file removal leaves the document for a retry to
// finish.
func DeleteImageSetInDB(id bson.ObjectID, userID string, admin bool) error {
	defer LockUserSets(userID)()
	filter := ownedFilter([]bson.ObjectID{id}, userID, admin)

	var entryToDelete ImageSetMongo
	if err := Collection.FindOne(context.Background(), filter).Decode(&entryToDelete); err != nil {
		return err
	}
	var imageNames []string
	for i := range entryToDelete.Image {
		imageNames = append(imageNames, entryToDelete.Image[i].Name)
	}
	log.Println("Image links to delete:" + strings.Join(imageNames, ", "))

	if err := DeleteFilesFromInfoList(entryToDelete.Path, entryToDelete.Image); err != nil {
		return fmt.Errorf("deleting image files: %w", err)
	}
	if err := DeleteLowResFile(entryToDelete.Path, entryToDelete.ThumbNail); err != nil {
		return fmt.Errorf("deleting thumbnail file: %w", err)
	}

	result, err := Collection.DeleteOne(context.Background(), filter)
	if err != nil {
		return fmt.Errorf("deleting image set: %w", err)
	}
	if result.DeletedCount == 0 {
		// a concurrent delete removed it first and records the counts itself
		return mongo.ErrNoDocuments
	}

	refreshUntagged(entryToDelete.KscopeUserId)
	if err := Tagger.RecordDeletion(entryToDelete.KscopeUserId, entryToDelete.Sources, entryToDelete.Tags); err != nil {
		return fmt.Errorf("undoing tag counts: %w", err)
	}

	log.Print("---delete complete--- ")
	return nil
}

// ErrSetsNotFound is returned by TagStatesForSets when some ids are missing
// or not the caller's. Callers map it to HTTP 404.
var ErrSetsNotFound = errors.New("image sets not found")

// SetTagState is the tag-related slice of an image set that tag override
// updates need to read.
type SetTagState struct {
	ID           bson.ObjectID   `bson:"_id"`
	KscopeUserId string          `bson:"kscope_userid"`
	Tags         []string        `bson:"tags"`
	AutoTags     []bson.ObjectID `bson:"autotags"`
}

// TagStatesForSets returns the tag state of every set in ids, restricted to
// userID's own sets unless admin is set. Returns ErrSetsNotFound naming any
// id that didn't match.
func TagStatesForSets(ids []bson.ObjectID, userID string, admin bool) ([]SetTagState, error) {
	opts := options.Find().SetProjection(bson.M{"kscope_userid": 1, "tags": 1, "autotags": 1})
	cursor, err := Collection.Find(context.Background(), ownedFilter(ids, userID, admin), opts)
	if err != nil {
		return nil, fmt.Errorf("finding image sets: %w", err)
	}
	defer cursor.Close(context.Background())

	var states []SetTagState
	if err := cursor.All(context.Background(), &states); err != nil {
		return nil, fmt.Errorf("finding image sets: %w", err)
	}

	found := make(map[bson.ObjectID]bool, len(states))
	for _, s := range states {
		found[s.ID] = true
	}
	var missing []string
	for _, id := range ids {
		if !found[id] {
			missing = append(missing, id.Hex())
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrSetsNotFound, strings.Join(missing, ", "))
	}
	return states, nil
}

// SaveTagOverrides sets every set in tagsByID to overrides and its own tags,
// in one bulk write. The ids must already be ownership-checked (see
// TagStatesForSets), and the caller holds LockUserSets from that read. Nil
// overrides are stored as an empty list.
func SaveTagOverrides(overrides []string, tagsByID map[bson.ObjectID][]string) error {
	if len(tagsByID) == 0 {
		return nil
	}
	if overrides == nil {
		overrides = []string{}
	}
	models := make([]mongo.WriteModel, 0, len(tagsByID))
	for id, tags := range tagsByID {
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.M{"_id": id}).
			SetUpdate(bson.M{"$set": bson.M{"tag_rule_overrides": overrides, "tags": tags}}))
	}
	if _, err := Collection.BulkWrite(context.Background(), models); err != nil {
		return fmt.Errorf("saving tag overrides: %w", err)
	}
	return nil
}

// OverrideMerge is one MergeTagOverrides change: entries are dropped from
// and added to tag_rule_overrides, and ids added to and dropped from tags.
type OverrideMerge struct {
	Drop     []string
	Add      []string
	TagsAdd  []string
	TagsDrop []string
}

// MergeTagOverrides applies m to every set in ids (userID's own unless
// admin) in one update, atomic per set: tag_rule_overrides becomes its
// entries minus m.Drop, plus m.Add without duplicates, and tags becomes tags
// plus m.TagsAdd minus m.TagsDrop. The caller holds LockUserSets from the read
// it computed its count changes from.
func MergeTagOverrides(ids []bson.ObjectID, userID string, admin bool, m OverrideMerge) error {
	arrayOrEmpty := func(field string) bson.D {
		return bson.D{{Key: "$ifNull", Value: bson.A{field, bson.A{}}}}
	}
	literal := func(values []string) bson.D {
		if values == nil {
			values = []string{}
		}
		return bson.D{{Key: "$literal", Value: values}}
	}

	keptOverrides := bson.D{{Key: "$filter", Value: bson.D{
		{Key: "input", Value: arrayOrEmpty("$tag_rule_overrides")},
		{Key: "cond", Value: bson.D{{Key: "$not", Value: bson.A{
			bson.D{{Key: "$in", Value: bson.A{"$$this", literal(m.Drop)}}},
		}}}},
	}}}
	update := mongo.Pipeline{{{Key: "$set", Value: bson.D{
		{Key: "tag_rule_overrides", Value: bson.D{{Key: "$setUnion", Value: bson.A{keptOverrides, literal(m.Add)}}}},
		{Key: "tags", Value: bson.D{{Key: "$setDifference", Value: bson.A{
			bson.D{{Key: "$setUnion", Value: bson.A{arrayOrEmpty("$tags"), literal(m.TagsAdd)}}},
			literal(m.TagsDrop),
		}}}},
	}}}}

	if _, err := Collection.UpdateMany(context.Background(), ownedFilter(ids, userID, admin), update); err != nil {
		return fmt.Errorf("merging tag overrides: %w", err)
	}
	return nil
}

// ParseSearchDate parses a fromDate/toDate search param: RFC3339 or a plain
// YYYY-MM-DD date (interpreted as UTC midnight).
func ParseSearchDate(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid date %q: expected RFC3339 or YYYY-MM-DD", s)
}

// buildTagCondition resolves term to AutoTag ids via Tagger.ResolveTagTerm
// and returns the condition matching sets whose Tags satisfies it: contains
// any resolved id, or has an empty Tags array if the reserved Untagged tag
// matched by name. A term matching nothing returns a condition that can
// never match, so it correctly excludes every result rather than being
// silently ignored.
func buildTagCondition(userID, term string) (bson.M, error) {
	ids, matchEmpty, err := Tagger.ResolveTagTerm(userID, term)
	if err != nil {
		return nil, fmt.Errorf("resolving tag term %q: %w", term, err)
	}
	var or bson.A
	if len(ids) > 0 {
		or = append(or, bson.M{"tags": bson.M{"$in": ids}})
	}
	if matchEmpty {
		or = append(or, EmptyTagsFilter())
	}
	switch len(or) {
	case 0:
		return bson.M{"tags": bson.M{"$in": bson.A{}}}, nil
	case 1:
		return or[0].(bson.M), nil
	default:
		return bson.M{"$or": or}, nil
	}
}

func titleCondition(term string) bson.M {
	return bson.M{"title": bson.M{"$regex": regexp.QuoteMeta(term), "$options": "i"}}
}

func authorCondition(term string) bson.M {
	return bson.M{"authors": bson.M{"$regex": regexp.QuoteMeta(term), "$options": "i"}}
}

func sourceCondition(term string) bson.M {
	return bson.M{"sources.name": bson.M{"$regex": regexp.QuoteMeta(term), "$options": "i"}}
}

/*This function builds the pipeline use by the SearchDBForImages function to query the DB*/
func FilterSearchPipeline(params SearchParams) (mongo.Pipeline, error) {
	pipeline := mongo.Pipeline{}

	//Make sure the user can only find unowned and their own uploads. This is
	//the leading stage, and the common prefix of every index this pipeline
	//relies on, so every query - filtered or not - gets at least this much
	//index support.
	pipeline = append(pipeline, bson.D{
		{Key: "$match", Value: bson.M{
			"kscope_userid": bson.M{
				"$in": []string{"", params.User},
			},
		}},
	})

	//Each entry below becomes its own AND'd clause - every additional term
	//narrows the result set further. A bare word becomes one AND'd clause
	//that is itself an OR across whichever categories are checkbox-enabled.
	var andClauses bson.A

	for _, term := range params.Tags {
		if term == "" {
			continue
		}
		cond, err := buildTagCondition(params.User, term)
		if err != nil {
			return nil, err
		}
		andClauses = append(andClauses, cond)
	}
	for _, term := range params.Titles {
		if term != "" {
			andClauses = append(andClauses, titleCondition(term))
		}
	}
	for _, term := range params.Authors {
		if term != "" {
			andClauses = append(andClauses, authorCondition(term))
		}
	}
	for _, term := range params.Sources {
		if term != "" {
			andClauses = append(andClauses, sourceCondition(term))
		}
	}
	for _, word := range params.Words {
		if word == "" {
			continue
		}
		var or bson.A
		if params.SearchTags {
			cond, err := buildTagCondition(params.User, word)
			if err != nil {
				return nil, err
			}
			or = append(or, cond)
		}
		if params.SearchTitles {
			or = append(or, titleCondition(word))
		}
		if params.SearchAuthors {
			or = append(or, authorCondition(word))
		}
		if params.SearchSources {
			or = append(or, sourceCondition(word))
		}
		switch len(or) {
		case 0:
			//no enabled category to check this word against - unsatisfiable,
			//not ignored, so the search doesn't silently fall back to unfiltered
			andClauses = append(andClauses, bson.M{"_id": bson.M{"$in": bson.A{}}})
		case 1:
			andClauses = append(andClauses, or[0])
		default:
			andClauses = append(andClauses, bson.M{"$or": or})
		}
	}

	//only appended when there's something to filter on, so a search with no
	//terms at all falls through to the unfiltered, newest-first listing
	if len(andClauses) > 0 {
		pipeline = append(pipeline, bson.D{{Key: "$match", Value: bson.M{"$and": andClauses}}})
	}

	dateMatch := bson.D{}
	if params.FromDateParsed != nil {
		dateMatch = append(dateMatch, bson.E{Key: "$gte", Value: *params.FromDateParsed})
	}
	if params.ToDateParsed != nil {
		dateMatch = append(dateMatch, bson.E{Key: "$lte", Value: *params.ToDateParsed})
	}
	if len(dateMatch) > 0 {
		pipeline = append(pipeline, bson.D{
			{Key: "$match", Value: bson.D{
				{Key: "date_added", Value: dateMatch},
			}},
		})
	}

	//Newest first, with an _id tie-breaker for full determinism when
	//multiple sets share a date_added (e.g. a batch zip import) - this is
	//what makes $skip/$limit pagination below consistent page-to-page,
	//since without a stable sort MongoDB doesn't guarantee document order.
	//Sitting directly after the indexed kscope_userid match with nothing
	//blocking index use in between, this can be served off the
	//{kscope_userid, date_added, _id} index without a separate in-memory
	//sort when no other filter clause forces a different index choice.
	pipeline = append(pipeline, bson.D{{Key: "$sort", Value: bson.D{
		{Key: "date_added", Value: -1},
		{Key: "_id", Value: -1},
	}}})

	//This section determines what values get returned from the documents
	project := bson.M{"$project": bson.D{
		{Key: "_id", Value: 1},  // return ID
		{Key: "tags", Value: 1}, // Add tags
		// {Key: "title", Value: 0},              // No title
		// {Key: "authors", Value: 0},            // No authors
		// {Key: "description", Value: 0},        // No description
		// {Key: "date_added", Value: 0},         // No dateAdded
		// {Key: "sources", Value: 0},            // No sources
		// {Key: "tag_rule_overrides", Value: 0}, // No tag_rule_overrides
		// count of images where active = true
		{Key: "activeImageCount", Value: bson.D{
			{Key: "$size", Value: bson.D{
				{Key: "$filter", Value: bson.D{
					{Key: "input", Value: bson.D{{Key: "$ifNull", Value: bson.A{"$images", bson.A{}}}}},
					{Key: "as", Value: "img"},
					{Key: "cond", Value: bson.D{{Key: "$eq", Value: bson.A{"$$img.active", true}}}},
				}},
			}},
		}},
	}}

	// needs a facet to get item count
	pipeline = append(pipeline, bson.D{
		{"$facet", bson.M{
			"totalCount": []bson.M{
				{"$count": "count"},
			},
			"imagesets": []bson.M{
				// Limit the number of returned documents and skip as many pages worth of documents as needed
				{"$skip": params.SkipCount},
				{"$limit": params.PageCount},
				//project to the return results of the itemsset
				project,
			},
		}},
	})

	pipeline = append(pipeline,
		bson.D{{"$project", bson.M{
			"imagesets": 1,
			"totalCount": bson.M{
				"$ifNull": bson.A{
					bson.M{"$arrayElemAt": bson.A{"$totalCount.count", 0}},
					0,
				},
			},
		}}},
	)

	return pipeline, nil
}

/*Provides image ID's and tags for images that match the query*/
func SearchDBForImages(params SearchParams) (bson.M, error) {
	pipeline, err := FilterSearchPipeline(params)
	if err != nil {
		return nil, err
	}

	cursor, err := Collection.Aggregate(context.Background(), pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())

	var results bson.M
	if !cursor.Next(context.Background()) {
		return nil, fmt.Errorf("Error: Query resulted in a nil return from the pipeline")
	}
	cursor.Decode(&results)

	// if err := cursor.All(context.Background(), &results); err != nil {
	// 	return nil, err
	// }

	return results, nil
}

// GetImageSetsBySourceIDs returns, for each of sourceIDs, every one of userId's
// sets holding a source named sourceName with that ID, oldest set first. IDs no
// set holds are left out. Only each set's ID, sources and its images' IDs,
// hashes and sizes are read, so the sets must never be written back.
func GetImageSetsBySourceIDs(userId string, sourceName string, sourceIDs []string) (map[string][]*ImageSetMongo, error) {
	ctx := context.Background()

	filter := bson.M{
		"kscope_userid": userId,
		"sources": bson.M{"$elemMatch": bson.M{
			"name":      sourceName,
			"source_id": bson.M{"$in": sourceIDs},
		}},
	}

	projection := bson.M{"sources": 1, "images.id": 1, "images.pixel_hash": 1, "images.pdq_hash": 1, "images.width": 1, "images.height": 1}
	cursor, err := Collection.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetProjection(projection))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var docs []ImageSetMongo
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, err
	}
	return groupSetsBySourceID(docs, sourceName, sourceIDs), nil
}

// groupSetsBySourceID lists each of docs, in order, under every one of
// sourceIDs it holds a source named name for, at most once per ID.
func groupSetsBySourceID(docs []ImageSetMongo, name string, sourceIDs []string) map[string][]*ImageSetMongo {

	requested := make(map[string]bool, len(sourceIDs))
	for _, id := range sourceIDs {
		requested[id] = true
	}

	grouped := make(map[string][]*ImageSetMongo, len(sourceIDs))
	for i := range docs {

		listed := make(map[string]bool)
		for _, src := range docs[i].Sources {

			if src.Name != name || !requested[src.SourceID] || listed[src.SourceID] {
				continue
			}
			listed[src.SourceID] = true
			grouped[src.SourceID] = append(grouped[src.SourceID], &docs[i])
		}
	}
	return grouped
}

// FindSyncedSourceIDs returns, once each and in ascending order, the source IDs
// of userID's sources named name that some set holds as neither untracked nor
// missing.
func FindSyncedSourceIDs(ctx context.Context, userID, name string) ([]string, error) {

	//$ne: true also matches copies stored without the field
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.M{
			"kscope_userid": userID,
			"sources":       bson.M{"$elemMatch": bson.M{"name": name, "untracked": bson.M{"$ne": true}, "source_missing": bson.M{"$ne": true}}},
		}}},
		{{Key: "$unwind", Value: "$sources"}},
		{{Key: "$match", Value: bson.M{"sources.name": name, "sources.untracked": bson.M{"$ne": true}, "sources.source_missing": bson.M{"$ne": true}}}},
		{{Key: "$group", Value: bson.M{"_id": "$sources.source_id"}}},
		{{Key: "$sort", Value: bson.M{"_id": 1}}},
	}

	cursor, err := Collection.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("finding synced %s sources: %w", name, err)
	}

	var found []struct {
		ID string `bson:"_id"`
	}

	if err := cursor.All(ctx, &found); err != nil {
		return nil, fmt.Errorf("reading synced %s sources: %w", name, err)
	}

	ids := make([]string, len(found))
	for i, doc := range found {
		ids[i] = doc.ID
	}
	return ids, nil
}

// loadOwnedSets returns userID's sets among ids, in the order of ids. Sets that
// are missing or not the user's are left out.
func loadOwnedSets(userID string, ids []bson.ObjectID) ([]ImageSetMongo, error) {

	//a nil list would be sent as $in: null, which MongoDB rejects
	if len(ids) == 0 {
		return nil, nil
	}

	cursor, err := Collection.Find(context.Background(), ownedFilter(ids, userID, false))
	if err != nil {
		return nil, fmt.Errorf("loading image sets: %w", err)
	}

	var found []ImageSetMongo
	if err := cursor.All(context.Background(), &found); err != nil {
		return nil, fmt.Errorf("loading image sets: %w", err)
	}

	byID := make(map[bson.ObjectID]ImageSetMongo, len(found))
	for _, set := range found {
		byID[set.ID] = set
	}

	ordered := make([]ImageSetMongo, 0, len(found))
	for _, id := range ids {
		if set, ok := byID[id]; ok {
			ordered = append(ordered, set)
		}
	}
	return ordered, nil
}

// loadSetReferences returns userID's sets among ids with only what the
// notification check reads: each source's name, source ID and image-change
// state, and the image IDs. Sets that are missing or not the user's are left
// out.
func loadSetReferences(ctx context.Context, userID string, ids []bson.ObjectID) ([]ImageSetMongo, error) {

	//a nil list would be sent as $in: null, which MongoDB rejects
	if len(ids) == 0 {
		return nil, nil
	}

	projection := bson.M{"kscope_userid": 1, "sources.name": 1, "sources.source_id": 1, "sources.image_change_state": 1, "images.id": 1}
	cursor, err := Collection.Find(ctx, ownedFilter(ids, userID, false), options.Find().SetProjection(projection))
	if err != nil {
		return nil, fmt.Errorf("loading image set references: %w", err)
	}

	var found []ImageSetMongo
	if err := cursor.All(ctx, &found); err != nil {
		return nil, fmt.Errorf("reading image set references: %w", err)
	}
	return found, nil
}

// isWritePossibleFromError reports whether a write that returned err may still have
// been applied: a network error once the request may have been sent, or a write
// concern error (the write was done, its confirmation wasn't). Any other error
// means the request never reached the server or the server refused it.
func isWritePossibleFromError(err error) bool {

	var exception mongo.WriteException
	return mongo.IsNetworkError(err) || (errors.As(err, &exception) && exception.WriteConcernError != nil)
}

// saveMergedSet writes a merge into set, only if its stored image IDs are still
// those of before. images is written only when the IDs or an active flag
// changed. When image 0 changed, the old thumbnail file is removed before the
// write clears its name (set.ThumbNail too), so the next view regenerates it; a
// failed removal is only logged. A set that no longer matches returns an error,
// and the write didn't land; after any other error it may have
// (isWritePossibleFromError). The caller holds LockUserSets.
func saveMergedSet(set *ImageSetMongo, before []ImageInfo) error {

	beforeIDs := make([]bson.ObjectID, len(before))
	for i, img := range before {
		beforeIDs[i] = img.ID
	}

	imagesChanged := len(set.Image) != len(before)
	for i := 0; !imagesChanged && i < len(before); i++ {
		imagesChanged = set.Image[i].ID != before[i].ID || set.Image[i].IsImageActive != before[i].IsImageActive
	}

	overrides := set.TagRuleOverrides
	if overrides == nil {
		overrides = []string{}
	}

	fields := bson.M{
		"sources":            set.Sources,
		"title":              set.Title,
		"authors":            set.Authors,
		"description":        set.Description,
		"type":               set.Itype,
		"other":              set.Other,
		"tag_rule_overrides": overrides,
		"date_added":         set.DateAdded,
	}
	maps.Copy(fields, tagFields(set))

	thumbnailCleared := false
	if imagesChanged {
		fields["images"] = set.Image
		thumbnailCleared = len(set.Image) > 0 && (len(before) == 0 || set.Image[0].ID != before[0].ID)
	}

	if thumbnailCleared {

		fields["thumbnail"] = ""
		//removed first: a name without its file regenerates, a file without its name is an orphan
		if err := DeleteLowResFile(set.Path, set.ThumbNail); err != nil {
			log.Printf("------ Warning: removing the old thumbnail of %s: %s ------", set.ID.Hex(), err)
		}
	}

	filter := bson.M{
		"_id":           set.ID,
		"kscope_userid": set.KscopeUserId,
		"$expr":         bson.M{"$eq": bson.A{"$images.id", bson.M{"$literal": beforeIDs}}},
	}
	result, err := Collection.UpdateOne(context.Background(), filter, bson.M{"$set": fields})
	if err != nil {
		return fmt.Errorf("saving merged image set: %w", err)
	}

	if result.MatchedCount == 0 {
		return fmt.Errorf("image set %s changed or was deleted before the merge was saved", set.ID.Hex())
	}

	if thumbnailCleared {
		set.ThumbNail = ""
	}
	return nil
}

// deleteCombinedSet deletes a set a combine absorbed, only if it still belongs
// to its owner and still holds exactly imageIDs; anything else is an error.
// Deletes the document only, not its files or tag counts.
func deleteCombinedSet(set *ImageSetMongo, imageIDs []bson.ObjectID) error {

	filter := bson.M{
		"_id":           set.ID,
		"kscope_userid": set.KscopeUserId,
		"$expr":         bson.M{"$eq": bson.A{"$images.id", bson.M{"$literal": imageIDs}}},
	}
	result, err := Collection.DeleteOne(context.Background(), filter)
	if err != nil {
		return fmt.Errorf("deleting combined image set %s: %w", set.ID.Hex(), err)
	}

	if result.DeletedCount == 0 {
		return fmt.Errorf("combined image set %s changed or was already deleted", set.ID.Hex())
	}
	return nil
}

// findSetIDsWithSource returns the IDs of userID's sets holding the source
// named name with sourceID, oldest set first.
func findSetIDsWithSource(userID, name, sourceID string) ([]bson.ObjectID, error) {

	filter := bson.M{
		"kscope_userid": userID,
		"sources":       bson.M{"$elemMatch": bson.M{"name": name, "source_id": sourceID}},
	}
	opts := options.Find().SetProjection(bson.M{"_id": 1}).SetSort(bson.D{{Key: "_id", Value: 1}})
	cursor, err := Collection.Find(context.Background(), filter, opts)
	if err != nil {
		return nil, fmt.Errorf("finding sets with source %s/%s: %w", name, sourceID, err)
	}

	var found []struct {
		ID bson.ObjectID `bson:"_id"`
	}
	if err := cursor.All(context.Background(), &found); err != nil {
		return nil, fmt.Errorf("finding sets with source %s/%s: %w", name, sourceID, err)
	}

	ids := make([]bson.ObjectID, len(found))
	for i, doc := range found {
		ids[i] = doc.ID
	}
	return ids, nil
}

/*Provides display info for the image you associated with the image ID*/
func GetImageInfoFromDB(paramIDs []bson.ObjectID, userID string) ([]bson.M, error) {

	cursor, err := Collection.Find(context.Background(),
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: paramIDs}}}},
		options.Find().SetProjection(bson.D{
			{Key: "_id", Value: 1},                // return ID
			{Key: "tags", Value: 1},               // keep tags
			{Key: "title", Value: 1},              // keep title
			{Key: "authors", Value: 1},            // keep authors
			{Key: "description", Value: 1},        // keep description
			{Key: "date_added", Value: 1},         // keep dateAdded
			{Key: "sources", Value: 1},            // keep sources
			{Key: "tag_rule_overrides", Value: 1}, // keep tag_rule_overrides
			{Key: "kscope_userid", Value: 1},      //keep user id for validation
			// count of images where active = true
			{Key: "activeImageCount", Value: bson.D{
				{Key: "$size", Value: bson.D{
					{Key: "$filter", Value: bson.D{
						{Key: "input", Value: "$images"},
						{Key: "as", Value: "img"},
						{Key: "cond", Value: bson.D{{Key: "$eq", Value: bson.A{"$$img.active", true}}}},
					}},
				}},
			}},
		}),
	)

	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())

	var results []bson.M

	if err := cursor.All(context.Background(), &results); err != nil {
		return nil, err
	}

	var filtered []bson.M
	hasCheckedAdmin := false
	isAdmin := false

	for _, doc := range results {

		// Safely read the field
		imageUserID, ok := doc["kscope_userid"].(string)

		//skip if access is denied
		if ok && imageUserID != "" && imageUserID != userID {
			//only checks db once and only when needed (lazy)
			if !hasCheckedAdmin {
				hasCheckedAdmin = true
				isAdmin = authutil.IsAdmin(userID)
			}
			if isAdmin {
				filtered = results
				break
			}
			continue
		}

		filtered = append(filtered, doc)
	}

	for i, _ := range results {
		delete(results[i], "kscope_userid")
	}

	return filtered, nil
}
