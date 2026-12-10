package imageset

import (
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/notification"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// useUnreachableCollection points Collection at a server that isn't there until
// the test ends, so every write fails as with the database down: nothing is
// sent.
func useUnreachableCollection(t *testing.T) {

	t.Helper()
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:1").SetServerSelectionTimeout(100 * time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}

	old := Collection
	Collection = client.Database("unreachable").Collection("imagesets")
	t.Cleanup(func() {
		Collection = old
		client.Disconnect(context.Background())
	})
}

// fakeTagger changes no tags, so a merge can run without a database.
type fakeTagger struct {
	processed   *bool             //set when ProcessSourceTags runs, if non-nil
	onProcess   func()            //called when ProcessSourceTags runs, if non-nil
	onRecompute func()            //called when RecomputeSystemTags runs, if non-nil
	processErr  error             //returned by ProcessSourceTags
	failSetID   bson.ObjectID     //if set, processErr is returned for this set only
	undone      *[]TagCountChange //each UndoTagCounts call, if non-nil
}

// ProcessSourceTags returns a change whose SourceName is the set's ID, so an
// undo can be traced to its set.
func (f fakeTagger) ProcessSourceTags(_ string, set *ImageSetMongo, _ int, _ []SourceTag) (TagCountChange, error) {
	if f.processed != nil {
		*f.processed = true
	}

	if f.onProcess != nil {
		f.onProcess()
	}

	change := TagCountChange{SourceName: set.ID.Hex()}
	if !f.failSetID.IsZero() && set.ID != f.failSetID {
		return change, nil
	}
	return change, f.processErr
}
func (fakeTagger) CombineTagOverrides(string, *ImageSetMongo, []string) (TagCountChange, error) {
	return TagCountChange{}, nil
}
func (fakeTagger) RecordDeletion(string, []SourceInfo, []string) error { return nil }

// RecomputeSystemTags returns a change naming the set, like ProcessSourceTags.
func (f fakeTagger) RecomputeSystemTags(_ string, set *ImageSetMongo) (TagCountChange, error) {
	if f.onRecompute != nil {
		f.onRecompute()
	}
	return TagCountChange{SourceName: set.ID.Hex()}, nil
}
func (f fakeTagger) UndoTagCounts(_ string, change TagCountChange) error {
	if f.undone != nil {
		*f.undone = append(*f.undone, change)
	}
	return nil
}
func (fakeTagger) RefreshUntaggedCount(string) error { return nil }
func (fakeTagger) ResolveTagTerm(string, string) ([]string, bool, error) {
	return nil, false, nil
}

func TestImportAttachSource(t *testing.T) {

	imageA, imageB, imageC := bson.NewObjectID(), bson.NewObjectID(), bson.NewObjectID()
	checked := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	older, newer := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)

	//a zip subset onto a synced copy: the synced copy's order, metadata and LastChecked are kept, and it stays tracked
	target := &ImageSetMongo{Title: "Old", Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "Old", AttributedTo: []bson.ObjectID{imageA, imageB, imageC}, LastChecked: checked, Date: older}}}
	incoming := &ImageSetMongo{Itype: "illust", Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "New", Date: newer, Untracked: true}}}
	index, isNew, storedBefore := importAttachSource(target, incoming, []bson.ObjectID{imageA, imageC})
	source := target.Sources[index]

	if isNew || index != 0 || !slices.Equal(source.AttributedTo, []bson.ObjectID{imageA, imageB, imageC}) {
		t.Errorf("zip subset: index %d, new %t, attributed %v; want 0, false, [A B C]", index, isNew, source.AttributedTo)
	}

	if storedBefore.Title != "Old" || !slices.Equal(storedBefore.AttributedTo, []bson.ObjectID{imageA, imageB, imageC}) {
		t.Errorf("zip subset: copy before %+v; want the stored copy as it was before the attach", storedBefore)
	}

	if source.Title != "Old" || target.Title != "Old" || !source.LastChecked.Equal(checked) || source.Untracked {
		t.Errorf("zip subset: titles %q/%q, LastChecked %v, untracked %t; want Old, Old, the synced %v and tracked", source.Title, target.Title, source.LastChecked, source.Untracked, checked)
	}

	if target.Itype != "illust" {
		t.Errorf("Itype = %q, want the empty one filled from the import", target.Itype)
	}

	//a sync's import onto a zip-only copy: its metadata and LastChecked apply, and the copy is tracked
	target = &ImageSetMongo{Title: "Zip", Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "Zip", AttributedTo: []bson.ObjectID{imageA}, Date: older, Untracked: true}}}
	importAttachSource(target, &ImageSetMongo{Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "Synced", Date: newer, LastChecked: checked}}}, []bson.ObjectID{imageA})
	if src := target.Sources[0]; src.Title != "Synced" || !src.LastChecked.Equal(checked) || src.Untracked {
		t.Errorf("sync onto zip: %+v, want the synced title and LastChecked, and tracked", src)
	}

	//both copies untracked (a zip onto a zip-only set): the later Date goes first, and a tie to the stored copy
	orders := []struct {
		name   string
		stored SourceInfo
		want   []bson.ObjectID
	}{
		{"zip Date later", SourceInfo{Date: older, LastAppliedUpdate: checked, Untracked: true}, []bson.ObjectID{imageB, imageA}},
		{"equal Date", SourceInfo{Date: newer, LastAppliedUpdate: checked, Untracked: true}, []bson.ObjectID{imageA, imageB}},
	}

	for _, tc := range orders {

		tc.stored.Name, tc.stored.SourceID, tc.stored.AttributedTo = "zipsrc", "501", []bson.ObjectID{imageA}
		target := &ImageSetMongo{Sources: []SourceInfo{tc.stored}}
		importAttachSource(target, &ImageSetMongo{Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Date: newer, Untracked: true}}}, []bson.ObjectID{imageB, imageA})
		if got := target.Sources[0].AttributedTo; !slices.Equal(got, tc.want) {
			t.Errorf("%s: attributed %v, want %v", tc.name, got, tc.want)
		}
	}

	//a zip onto a zip copy a sync stamped while hidden: the zip's metadata applies, the stamp stays
	target = &ImageSetMongo{Title: "Old", Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Title: "Old", AttributedTo: []bson.ObjectID{imageA}, LastChecked: checked, Date: older, Untracked: true}}}
	importAttachSource(target, &ImageSetMongo{Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Title: "New", Date: newer, Untracked: true}}}, []bson.ObjectID{imageA})
	if src := target.Sources[0]; src.Title != "New" || !src.Date.Equal(newer) || !src.LastChecked.Equal(checked) || !src.Untracked {
		t.Errorf("zip onto zip: %+v, want the zip's title and Date, LastChecked %v kept, and still untracked", src, checked)
	}

	//a held zip-only copy keeps its Date, while the zip's metadata still applies
	target = &ImageSetMongo{Title: "Old", Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "Old", AttributedTo: []bson.ObjectID{imageA}, LastChecked: checked, Date: older, ImageChangeState: ImageChangePending, Untracked: true}}}
	importAttachSource(target, &ImageSetMongo{Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "New", Date: newer, Untracked: true}}}, []bson.ObjectID{imageA})
	if src := target.Sources[0]; !src.Date.Equal(older) || src.Title != "New" || src.ImageChangeState != ImageChangePending {
		t.Errorf("held copy %+v: want its Date kept, the zip's title applied and the state kept", src)
	}

	//a zip onto an untracked copy: only a later date applies its metadata
	japanMorning := time.Date(2026, 9, 4, 23, 0, 0, 0, time.UTC)
	zipDay := DayOnlyDate(japanMorning.AddDate(0, 0, 1))
	byDate := []struct {
		name             string
		storedDate       time.Time
		storedApplied    time.Time
		zipDate          time.Time
		wantTitle        string
		wantDate         time.Time
		wantAttributedTo []bson.ObjectID
	}{
		{"once-synced, the zip on the next UTC day", japanMorning, checked, zipDay, "Stored", japanMorning, []bson.ObjectID{imageA, imageB}},
		{"once-synced, the zip two days later", japanMorning, checked, DayOnlyDate(japanMorning.AddDate(0, 0, 2)), "Zip", DayOnlyDate(japanMorning.AddDate(0, 0, 2)), []bson.ObjectID{imageB, imageA}},
		{"day-only, the zip on the same day", zipDay, checked, zipDay, "Stored", zipDay, []bson.ObjectID{imageA, imageB}},
		{"day-only, the zip the next day", zipDay, checked, zipDay.AddDate(0, 0, 1), "Zip", zipDay.AddDate(0, 0, 1), []bson.ObjectID{imageB, imageA}},
		{"day-only, the zip a day earlier", zipDay, checked, zipDay.AddDate(0, 0, -1), "Stored", zipDay, []bson.ObjectID{imageA, imageB}},
		{"undated, an undated zip", time.Time{}, checked, time.Time{}, "Stored", time.Time{}, []bson.ObjectID{imageA, imageB}},
		{"undated, a dated zip", time.Time{}, checked, zipDay, "Zip", zipDay, []bson.ObjectID{imageB, imageA}},
		//only a manual DB edit leaves a stored copy unapplied; the winner test's full tie then orders the zip first
		{"day-only without LastAppliedUpdate, the zip on the same day", zipDay, time.Time{}, zipDay, "Stored", zipDay, []bson.ObjectID{imageB, imageA}},
	}

	for _, tc := range byDate {

		target := &ImageSetMongo{Title: "Stored", Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "Stored", AttributedTo: []bson.ObjectID{imageA}, Date: tc.storedDate, LastAppliedUpdate: tc.storedApplied, Untracked: true}}}
		importAttachSource(target, &ImageSetMongo{Sources: []SourceInfo{{Name: "pixiv", SourceID: "7", Title: "Zip", Date: tc.zipDate, Untracked: true}}}, []bson.ObjectID{imageB, imageA})
		src := target.Sources[0]

		if src.Title != tc.wantTitle || !src.Date.Equal(tc.wantDate) || !src.Untracked {
			t.Errorf("%s: title %q, Date %v, untracked %t; want %q, %v and untracked", tc.name, src.Title, src.Date, src.Untracked, tc.wantTitle, tc.wantDate)
		}

		if !slices.Equal(src.AttributedTo, tc.wantAttributedTo) {
			t.Errorf("%s: attributed %v, want %v", tc.name, src.AttributedTo, tc.wantAttributedTo)
		}
	}

	//a new source: appended with its tags cleared and its description joined
	target = &ImageSetMongo{Itype: "manga", Description: "first", Sources: []SourceInfo{{Name: "upload", AttributedTo: []bson.ObjectID{imageA}}}}
	incoming = &ImageSetMongo{Itype: "illust", Sources: []SourceInfo{{Name: "other", SourceID: "601", Description: "second", Tags: []SourceTag{{Default: "cat"}}}}}
	index, isNew, storedBefore = importAttachSource(target, incoming, []bson.ObjectID{imageA})
	source = target.Sources[index]

	if !isNew || index != 1 || len(source.Tags) != 0 || !slices.Equal(source.AttributedTo, []bson.ObjectID{imageA}) {
		t.Errorf("new source: index %d, new %t, tags %v, attributed %v; want 1, true, none, [A]", index, isNew, source.Tags, source.AttributedTo)
	}

	if !reflect.DeepEqual(storedBefore, SourceInfo{}) {
		t.Errorf("new source: copy before %+v, want none", storedBefore)
	}

	if target.Description != "first\n\nsecond" || target.Itype != "manga" {
		t.Errorf("description %q, Itype %q; want the descriptions joined and the set's own Itype kept", target.Description, target.Itype)
	}

	//an ID-less upload is the same source as upload, but not as upload with an ID
	target = &ImageSetMongo{Sources: []SourceInfo{{Name: "upload", AttributedTo: []bson.ObjectID{imageA}}}}
	if _, isNew, _ := importAttachSource(target, &ImageSetMongo{Sources: []SourceInfo{{Name: "upload"}}}, []bson.ObjectID{imageA}); isNew {
		t.Error("upload without an ID was added as a new source beside upload without an ID")
	}

	if _, isNew, _ := importAttachSource(target, &ImageSetMongo{Sources: []SourceInfo{{Name: "upload", SourceID: "9"}}}, []bson.ObjectID{imageA}); !isNew {
		t.Error("upload with an ID was treated as the ID-less upload source")
	}
}

func TestMergeIntoSetChecksAttributionFirst(t *testing.T) {

	folder := t.TempDir() + "/"
	imageA, missing := bson.NewObjectID(), bson.NewObjectID()
	target := &ImageSetMongo{
		ID:      bson.NewObjectID(),
		Path:    folder,
		Image:   []ImageInfo{{ID: imageA}},
		Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", AttributedTo: []bson.ObjectID{imageA, missing}}},
	}
	incoming := &ImageSetMongo{Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501"}}}
	prepared := []PreparedImage{preparedWithPixels(1), preparedWithPixels(2)}
	match := mergeCandidate{set: target, scenario: scenarioAddition, exactOf: [][]bson.ObjectID{{imageA}, nil}}

	//no Tagger here, so getting past the check would crash in ProcessSourceTags
	item, _ := mergeIntoSet("user1", "group", incoming, prepared, match)
	if item.Kind != notification.ItemFailed {
		t.Errorf("item = %+v, want a failed item for the broken attribution", item)
	}

	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 0 {
		t.Errorf("%d files were written before the attribution check", len(entries))
	}
}

func TestMergeIntoSetUnchanged(t *testing.T) {

	previous := Tagger
	Tagger = fakeTagger{}
	defer func() { Tagger = previous }()

	imageA, imageB := bson.NewObjectID(), bson.NewObjectID()
	target := &ImageSetMongo{
		ID:      bson.NewObjectID(),
		Title:   "Title",
		Authors: []string{unknownAuthor},
		Image:   []ImageInfo{{ID: imageA}, {ID: imageB}},
		Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Title: "Title", AttributedTo: []bson.ObjectID{imageA, imageB}}},
	}
	incoming := &ImageSetMongo{Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Title: "Title"}}}
	prepared := []PreparedImage{preparedWithPixels(1), preparedWithPixels(2)}
	match := mergeCandidate{set: target, scenario: scenarioDuplicate, exactOf: [][]bson.ObjectID{{imageA}, {imageB}}}

	//no database here, so attempting the write would crash on the nil Collection
	item, outcome := mergeIntoSet("user1", "group", incoming, prepared, match)
	if item.Kind != notification.ItemUnchanged || outcome.imagesAdded {
		t.Errorf("item = %+v, imagesAdded %t; want unchanged with nothing added", item, outcome.imagesAdded)
	}
}

func TestMergeIntoSetSeesTagTranslationChange(t *testing.T) {

	imageA, imageB := bson.NewObjectID(), bson.NewObjectID()
	target := &ImageSetMongo{
		ID:      bson.NewObjectID(),
		Title:   "Title",
		Authors: []string{unknownAuthor},
		Image:   []ImageInfo{{ID: imageA}, {ID: imageB}},
		Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Title: "Title", AttributedTo: []bson.ObjectID{imageA, imageB}, Tags: []SourceTag{{Default: "cat"}}}},
	}

	//the tag step fills in a translation in place, as reconcileSourceTags does
	previous := Tagger
	Tagger = fakeTagger{onProcess: func() { target.Sources[0].Tags[0].EN = "cat" }}
	defer func() { Tagger = previous }()
	useUnreachableCollection(t)

	incoming := &ImageSetMongo{Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Title: "Title"}}}
	prepared := []PreparedImage{preparedWithPixels(1), preparedWithPixels(2)}
	match := mergeCandidate{set: target, scenario: scenarioDuplicate, exactOf: [][]bson.ObjectID{{imageA}, {imageB}}}

	//a real change is written, and the write fails against the unreachable database
	if item, _ := mergeIntoSet("user1", "group", incoming, prepared, match); item.Kind != notification.ItemFailed {
		t.Errorf("item = %+v, want a failed item from the attempted write: a new translation is a real change", item)
	}
}

func TestMergeIntoSetResetsHeldCopiesOnAddition(t *testing.T) {

	previous, volume := Tagger, BackendVolumeLocation
	BackendVolumeLocation = t.TempDir()
	defer func() { Tagger, BackendVolumeLocation = previous, volume }()
	if err := os.MkdirAll(tempDir(), 0700); err != nil {
		t.Fatal(err)
	}

	//ProcessSourceTags always runs, so failing it stops each merge before the database
	Tagger = fakeTagger{processErr: errors.New("stop before the database")}
	newPage := preparedWithPixels(3)
	newPage.Media, newPage.Format = writeTestFile(t, "new.png", []byte("pixels")), "png"

	checked := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	heldDate, zipDate := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		scenario mergeScenario
		new      bool
		want     []ImageChangeState
	}{
		{"addition", scenarioAddition, true, []ImageChangeState{ImageChangeNone, ImageChangeNone}},
		{"less", scenarioLess, false, []ImageChangeState{ImageChangePending, ImageChangeDeclined}},
	}

	for _, tc := range tests {

		folder := filepath.Join(BackendVolumeLocation, tc.name) + "/"
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}

		imageA, imageB := bson.NewObjectID(), bson.NewObjectID()
		target := &ImageSetMongo{
			ID:    bson.NewObjectID(),
			Path:  folder,
			Image: []ImageInfo{{ID: imageA}, {ID: imageB}},
			Sources: []SourceInfo{
				{Name: "zipsrc", SourceID: "501", AttributedTo: []bson.ObjectID{imageA, imageB}, LastChecked: checked, Date: heldDate, ImageChangeState: ImageChangePending},
				{Name: "other", SourceID: "601", AttributedTo: []bson.ObjectID{imageA}, ImageChangeState: ImageChangeDeclined},
			},
		}
		incoming := &ImageSetMongo{Sources: []SourceInfo{{Name: "zipsrc", SourceID: "501", Date: zipDate}}}
		prepared := []PreparedImage{preparedWithPixels(1)}
		match := mergeCandidate{set: target, scenario: tc.scenario, exactOf: [][]bson.ObjectID{{imageA}}}
		if tc.new {
			prepared, match.exactOf = append(prepared, preparedWithPixels(2), newPage), [][]bson.ObjectID{{imageA}, {imageB}, nil}
		}

		item, outcome := mergeIntoSet("user1", "group", incoming, prepared, match)
		if item.Kind != notification.ItemFailed {
			t.Fatalf("%s: item %+v, want the failed tag step", tc.name, item)
		}

		//the target is never restored, so it shows what the write would have stored
		got := []ImageChangeState{target.Sources[0].ImageChangeState, target.Sources[1].ImageChangeState}
		if !slices.Equal(got, tc.want) || !target.Sources[0].Date.Equal(heldDate) {
			t.Errorf("%s: states %q, held copy's Date %v; want %q and its Date kept", tc.name, got, target.Sources[0].Date, tc.want)
		}

		//the write never landed, so the copies are still held where they're stored
		if len(outcome.heldCopies) != 0 {
			t.Errorf("%s: the failed write reported held-copy changes %+v", tc.name, outcome.heldCopies)
		}

		if entries, _ := os.ReadDir(folder); len(entries) != 0 {
			t.Errorf("%s: the failed merge left %d files behind", tc.name, len(entries))
		}
	}
}
