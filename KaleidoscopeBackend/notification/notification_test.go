package notification

import (
	"encoding/json"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestImportReportRecord(t *testing.T) {
	r := NewImportReport("pixiv")
	r.Record(
		ItemResult{Kind: ItemAdded, Ref: "1"},
		ItemResult{Kind: ItemUpdated, Ref: "2"},
		ItemResult{Kind: ItemPending, Ref: "3"},
		ItemResult{Kind: ItemSkipped, Ref: "4"},
		ItemResult{Kind: ItemFailed, Ref: "5"},
		ItemResult{Kind: ItemMissing, Ref: "6"},
		ItemResult{Kind: ItemUnchanged, Ref: "7"},
		ItemResult{Kind: ItemUnchanged, Ref: "8"},
	)
	lists := map[string][]ItemResult{
		"1": r.Added, "2": r.Updated, "3": r.Pending, "4": r.Skipped, "5": r.Failed, "6": r.Missing,
	}
	for ref, list := range lists {
		if len(list) != 1 || list[0].Ref != ref {
			t.Errorf("result %s landed in %v", ref, list)
		}
	}
	if r.Unchanged != 2 {
		t.Errorf("Unchanged = %d, want 2", r.Unchanged)
	}
}

func TestImportReportStats(t *testing.T) {

	r := NewImportReport("pixiv")
	kinds := []ItemKind{ItemAdded, ItemUpdated, ItemPending, ItemSkipped, ItemFailed, ItemMissing, ItemUnchanged}
	for i, kind := range kinds {
		for range i + 1 {
			r.Record(ItemResult{Kind: kind})
		}
	}

	want := ImportStats{Added: 1, Updated: 2, Pending: 3, Skipped: 4, Failed: 5, Missing: 6, Unchanged: 7}
	if got := r.Stats(); got != want {
		t.Errorf("stats %+v, want %+v", got, want)
	}
}

func TestNewNotification(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	report := func(outcome Outcome, results ...ItemResult) *ImportReport {
		r := NewImportReport("pixiv")
		r.Record(results...)
		r.Finish(outcome, nil)
		return r
	}
	tests := []struct {
		name       string
		payload    Payload
		wantType   Type
		wantStatus Status
		wantRead   bool
	}{
		{"nothing to look at", report(OutcomeCompleted, ItemResult{Kind: ItemSkipped}, ItemResult{Kind: ItemUnchanged}), TypeImportReport, "", true},
		{"an added item", report(OutcomeCompleted, ItemResult{Kind: ItemAdded}), TypeImportReport, "", false},
		{"a failed item", report(OutcomeCompleted, ItemResult{Kind: ItemFailed}), TypeImportReport, "", false},
		{"a failed run", report(OutcomeFailed), TypeImportReport, "", false},
		{"a cancel with nothing changed", report(OutcomeCancelled), TypeImportReport, "", true},
		{"suggested merge", SuggestedMerge{}, TypeSuggestedMerge, StatusPending, false},
		{"pending image update", PendingImageUpdate{}, TypePendingImageUpdate, StatusPending, false},
	}
	for _, tt := range tests {
		n := newNotification("user1", tt.payload, now)
		if n.UserID != "user1" || n.Type != tt.wantType || n.Status != tt.wantStatus {
			t.Errorf("%s: user %q, type %q, status %q", tt.name, n.UserID, n.Type, n.Status)
		}
		if !n.CreatedAt.Equal(now) || !n.UpdatedAt.Equal(now) {
			t.Errorf("%s: CreatedAt %v, UpdatedAt %v, want both %v", tt.name, n.CreatedAt, n.UpdatedAt, now)
		}
		if read := !n.ReadAt.IsZero(); read != tt.wantRead {
			t.Errorf("%s: starts read = %t, want %t", tt.name, read, tt.wantRead)
		}
	}

	encoded, err := bson.Marshal(newNotification("user1", report(OutcomeFailed), now))
	if err != nil {
		t.Fatal(err)
	}
	raw := bson.Raw(encoded)
	if origin, err := raw.LookupErr("payload", "origin"); err != nil || origin.StringValue() != "pixiv" {
		t.Errorf("payload.origin = %v (%v), want pixiv", origin, err)
	}
	if _, err := raw.LookupErr("read_at"); err == nil {
		t.Error("an unread notification stored read_at")
	}
}

func TestPendingImageUpdateStoredFlat(t *testing.T) {

	setID := bson.NewObjectID()
	update := PendingImageUpdate{PendingUpdateKey{SetID: setID, Service: "pixiv", SourceID: "7"}}
	encoded, err := bson.Marshal(newNotification("user1", update, time.Now()))
	if err != nil {
		t.Fatal(err)
	}

	//the partial index and every lookup read payload.set_id, so the key must not nest
	raw := bson.Raw(encoded)
	if got, err := raw.LookupErr("payload", "set_id"); err != nil || got.ObjectID() != setID {
		t.Errorf("payload.set_id = %v (%v), want %s", got, err, setID.Hex())
	}

	if got, err := raw.LookupErr("payload", "service"); err != nil || got.StringValue() != "pixiv" {
		t.Errorf("payload.service = %v (%v), want pixiv", got, err)
	}

	if got, err := raw.LookupErr("payload", "source_id"); err != nil || got.StringValue() != "7" {
		t.Errorf("payload.source_id = %v (%v), want 7", got, err)
	}
}

func TestDecodeStoredNotification(t *testing.T) {

	created, read := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	setID, candidateID := bson.NewObjectID(), bson.NewObjectID()
	pair := ImagePair{ImageID: bson.NewObjectID(), CandidateImageID: bson.NewObjectID(), Match: MatchSimilar}
	key := PendingUpdateKey{SetID: setID, Service: "pixiv", SourceID: "7"}

	report := NewImportReport("pixiv")
	report.Record(ItemResult{Kind: ItemAdded, Ref: "7", SetID: setID})
	report.Finish(OutcomeCompleted, nil)

	samples := map[Type]Payload{
		TypeImportReport:       report,
		TypeSuggestedMerge:     SuggestedMerge{SetID: setID, Candidates: []MergeCandidate{{SetID: candidateID, Pairs: []ImagePair{pair}}}},
		TypePendingImageUpdate: PendingImageUpdate{key},
	}

	//stores n as Publish would and decodes it back
	roundTrip := func(n Notification) (Notification, error) {

		t.Helper()
		encoded, err := bson.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}

		var got Notification
		err = bson.Unmarshal(encoded, &got)
		return got, err
	}

	for _, typ := range knownTypes {

		payload, ok := samples[typ]
		if !ok {
			t.Errorf("no sample for %s", typ)
			continue
		}

		n := newNotification("user1", payload, created)
		n.ID = bson.NewObjectID()
		got, err := roundTrip(n)
		if err != nil {
			t.Errorf("%s: %v", typ, err)
			continue
		}

		if got.ID != n.ID || got.UserID != "user1" || got.Type != typ || got.Status != n.Status || !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(created) || !got.ReadAt.IsZero() {
			t.Errorf("%s: envelope %+v, want %+v", typ, got, n)
		}

		if got.Payload.envelope().typ != typ {
			t.Errorf("%s: payload decoded as %T", typ, got.Payload)
			continue
		}

		switch p := got.Payload.(type) {
		case *ImportReport:
			if p.Origin != "pixiv" || len(p.Added) != 1 || p.Added[0].Ref != "7" || p.Added[0].SetID != setID {
				t.Errorf("import report payload %+v, want origin pixiv and one added item for set %s", p, setID.Hex())
			}
		case SuggestedMerge:
			if p.SetID != setID || len(p.Candidates) != 1 || p.Candidates[0].SetID != candidateID || len(p.Candidates[0].Pairs) != 1 || p.Candidates[0].Pairs[0] != pair {
				t.Errorf("suggested merge payload %+v, want one candidate with the pair", p)
			}
		case PendingImageUpdate:
			if p.PendingUpdateKey != key {
				t.Errorf("pending update payload %+v, want key %+v", p, key)
			}
		}
	}

	declined := newNotification("user1", PendingImageUpdate{key}, created)
	declined.ID, declined.Status, declined.ReadAt = bson.NewObjectID(), StatusDeclined, read
	if got, err := roundTrip(declined); err != nil || got.Status != StatusDeclined || !got.ReadAt.Equal(read) {
		t.Errorf("a read, declined one: %+v (%v), want status declined and read at %v", got, err, read)
	}

	bogus, err := bson.Marshal(bson.M{"_id": bson.NewObjectID(), "type": "bogus", "payload": bson.M{"x": 1}})
	if err != nil {
		t.Fatal(err)
	}

	kept := Notification{ID: bson.NewObjectID(), Type: TypeImportReport}
	got := kept
	if err := bson.Unmarshal(bogus, &got); err == nil {
		t.Errorf("a bogus type decoded without an error: %+v", got)
	}

	if got.ID != kept.ID || got.Type != kept.Type {
		t.Errorf("a failed decode changed the notification to %+v", got)
	}
}

func TestNotificationJSON(t *testing.T) {

	setID := bson.NewObjectID()
	report := NewImportReport("pixiv")
	report.Record(ItemResult{Kind: ItemAdded, Ref: "with set", SetID: setID}, ItemResult{Kind: ItemFailed, Ref: "without set", Reason: "server error"})
	report.Finish(OutcomeCompleted, nil)

	unread := newNotification("user1", report, time.Now())
	read := newNotification("user1", PendingImageUpdate{PendingUpdateKey{SetID: setID, Service: "pixiv", SourceID: "7"}}, time.Now())
	read.ReadAt = time.Now()

	toMap := func(n Notification) map[string]any {

		t.Helper()
		encoded, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}

		var m map[string]any
		if err := json.Unmarshal(encoded, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	unreadJSON, readJSON := toMap(unread), toMap(read)
	if _, ok := unreadJSON["read_at"]; ok {
		t.Errorf("an unread notification has read_at: %v", unreadJSON["read_at"])
	}

	if _, ok := readJSON["read_at"]; !ok {
		t.Error("a read notification has no read_at")
	}

	if _, ok := unreadJSON["status"]; ok {
		t.Errorf("a receipt has status: %v", unreadJSON["status"])
	}

	payload := unreadJSON["payload"].(map[string]any)
	added, failed := payload["added"].([]any)[0].(map[string]any), payload["failed"].([]any)[0].(map[string]any)
	if added["set_id"] != setID.Hex() {
		t.Errorf("an item with a set has set_id %v, want %s", added["set_id"], setID.Hex())
	}

	if _, ok := failed["set_id"]; ok {
		t.Errorf("an item without a set has set_id: %v", failed["set_id"])
	}

	key := readJSON["payload"].(map[string]any)
	if key["set_id"] != setID.Hex() || key["service"] != "pixiv" || key["source_id"] != "7" {
		t.Errorf("pending update payload %v, want set_id, service and source_id at its top level", key)
	}
}
