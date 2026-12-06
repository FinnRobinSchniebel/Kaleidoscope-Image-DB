//go:build integration

package notification

import (
	"encoding/json"
	"io"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// newNotificationApp serves the three notification routes as userID.
func newNotificationApp(userID string) *fiber.App {

	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("UserID", userID)
		return c.Next()
	})
	app.Get("/api/notifications", ListNotificationsHandler)
	app.Get("/api/notifications/counts", NotificationCountsHandler)
	app.Post("/api/notifications/read", MarkReadHandler)
	return app
}

// sendRequest sends body to app as JSON (no body when empty) and returns the
// response's status and body.
func sendRequest(t *testing.T, app *fiber.App, method, target, body string) (int, string) {

	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(got)
}

func TestNotificationRoutes(t *testing.T) {

	useNotificationsTestDatabase(t)
	created := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)

	//stores payload for user, unread, at created plus minutes
	add := func(user string, payload Payload, minutes int) bson.ObjectID {

		t.Helper()
		n := newNotification(user, payload, created.Add(time.Duration(minutes)*time.Minute))
		n.ReadAt = time.Time{}
		return storeNotification(t, n)
	}

	type listed struct {
		Notifications []map[string]any `json:"notifications"`
		NextCursor    string           `json:"next_cursor"`
	}

	//GETs target from app and decodes the page of a 200
	list := func(app *fiber.App, target string) (int, listed, string) {

		t.Helper()
		status, body := sendRequest(t, app, "GET", target, "")
		var page listed
		if status == fiber.StatusOK {

			if err := json.Unmarshal([]byte(body), &page); err != nil {
				t.Fatalf("decoding %s: %v", body, err)
			}
		}
		return status, page, body
	}

	//the unread and action-needed counts of app's user, from a body of exactly those two keys
	counts := func(app *fiber.App) (map[Type]int64, int64) {

		t.Helper()
		status, body := sendRequest(t, app, "GET", "/api/notifications/counts", "")
		if status != fiber.StatusOK {
			t.Fatalf("counts: %d %s", status, body)
		}

		var parts map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &parts); err != nil || len(parts) != 2 || parts["unread"] == nil || parts["action_needed"] == nil {
			t.Fatalf("counts: %s (%v), want only unread and action_needed", body, err)
		}

		var unread map[Type]int64
		var actionNeeded int64
		if err := json.Unmarshal(parts["unread"], &unread); err != nil {
			t.Fatalf("decoding unread in %s: %v", body, err)
		}

		if err := json.Unmarshal(parts["action_needed"], &actionNeeded); err != nil {
			t.Fatalf("decoding action_needed in %s: %v", body, err)
		}
		return unread, actionNeeded
	}

	//a mark-read body naming ids
	idsBody := func(ids []string) string {

		t.Helper()
		encoded, err := json.Marshal(map[string][]string{"ids": ids})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}

	user1 := newNotificationApp("user1")
	report := add("user1", &ImportReport{Origin: "3c-a.zip"}, 3)
	suggestion := add("user1", SuggestedMerge{SetID: bson.NewObjectID()}, 2)
	update := add("user1", PendingImageUpdate{PendingUpdateKey{SetID: bson.NewObjectID(), Service: "pixiv", SourceID: "7"}}, 1)
	other := add("user2", SuggestedMerge{SetID: bson.NewObjectID()}, 4)

	status, page, body := list(user1, "/api/notifications?limit=2")
	if status != fiber.StatusOK || len(page.Notifications) != 2 || page.Notifications[0]["id"] != report.Hex() || page.Notifications[1]["id"] != suggestion.Hex() {
		t.Fatalf("a. limit 2: %d %s, want the report and the suggestion", status, body)
	}

	if origin := page.Notifications[0]["payload"].(map[string]any)["origin"]; origin != "3c-a.zip" {
		t.Errorf("a. the report's payload origin is %v, want 3c-a.zip", origin)
	}

	if _, ok := page.Notifications[0]["read_at"]; ok {
		t.Errorf("a. an unread notification has read_at: %v", page.Notifications[0]["read_at"])
	}

	if status, next, body := list(user1, "/api/notifications?limit=2&cursor="+page.NextCursor); status != fiber.StatusOK || len(next.Notifications) != 1 || next.Notifications[0]["id"] != update.Hex() || next.NextCursor != "" {
		t.Errorf("a. the next page: %d %s, want only the pending update and no cursor", status, body)
	}

	if status, body := sendRequest(t, newNotificationApp("user3"), "GET", "/api/notifications", ""); status != fiber.StatusOK || !strings.Contains(body, `"notifications":[]`) {
		t.Errorf("a. a user with none: %d %s, want an empty list", status, body)
	}

	rejected := []struct{ query, named string }{
		{"type=bogus", "bogus"},
		{"status=bogus", "bogus"},
		{"read=maybe", "maybe"},
		{"read=1", `"1"`},
		{"cursor=garbage", "garbage"},
		{"cursor=" + other.Hex(), other.Hex()},
		{"limit=abc", "abc"},
		{"limit=-1", "-1"},
	}
	for _, tt := range rejected {

		if status, body := sendRequest(t, user1, "GET", "/api/notifications?"+tt.query, ""); status != fiber.StatusBadRequest || !strings.Contains(body, tt.named) {
			t.Errorf("b. %s: %d %s, want 400 naming %s", tt.query, status, body, tt.named)
		}
	}

	if status, page, body := list(user1, "/api/notifications?type=import_report,,suggested_merge"); status != fiber.StatusOK || len(page.Notifications) != 2 {
		t.Errorf("b. an empty type segment: %d %s, want the report and the suggestion", status, body)
	}

	rIDs := make([]string, 101)
	for i := range rIDs {
		rIDs[i] = add("userR", &ImportReport{Origin: "zip"}, i).Hex()
	}
	userR := newNotificationApp("userR")

	if status, page, _ := list(userR, "/api/notifications?limit=0"); status != fiber.StatusOK || len(page.Notifications) != defaultPageLimit || page.NextCursor == "" {
		t.Errorf("c. limit 0: %d, %d items, cursor %q; want %d and a cursor", status, len(page.Notifications), page.NextCursor, defaultPageLimit)
	}

	if status, page, _ := list(userR, "/api/notifications?limit=1000"); status != fiber.StatusOK || len(page.Notifications) != maxPageLimit || page.NextCursor == "" {
		t.Errorf("c. limit 1000: %d, %d items, cursor %q; want %d and a cursor", status, len(page.Notifications), page.NextCursor, maxPageLimit)
	}

	want := map[Type]int64{TypeImportReport: 1, TypeSuggestedMerge: 1, TypePendingImageUpdate: 1}
	if unread, actionNeeded := counts(user1); !maps.Equal(unread, want) || actionNeeded != 2 {
		t.Errorf("d. unread counts %v and action needed %d, want %v and 2", unread, actionNeeded, want)
	}

	if status, body := sendRequest(t, user1, "POST", "/api/notifications/read", idsBody([]string{suggestion.Hex()})); status != fiber.StatusOK || body != `{"read":["`+suggestion.Hex()+`"]}` {
		t.Errorf("e. marking the suggestion read: %d %s, want 200 listing it", status, body)
	}

	want[TypeSuggestedMerge] = 0
	if unread, actionNeeded := counts(user1); !maps.Equal(unread, want) || actionNeeded != 2 {
		t.Errorf("e. after marking the suggestion read, unread counts %v and action needed %d, want %v and 2", unread, actionNeeded, want)
	}

	if status, body := sendRequest(t, user1, "POST", "/api/notifications/read", idsBody([]string{other.Hex()})); status != fiber.StatusOK || body != `{"read":[]}` {
		t.Errorf("e. user2's ID: %d %s, want 200 with an empty list", status, body)
	}

	badBodies := map[string]string{
		"an invalid hex":          idsBody([]string{"xyz"}),
		"an empty list":           idsBody([]string{}),
		"101 IDs":                 idsBody(rIDs),
		"a body that won't parse": `{"ids":`,
	}
	for name, badBody := range badBodies {

		if status, body := sendRequest(t, userR, "POST", "/api/notifications/read", badBody); status != fiber.StatusBadRequest {
			t.Errorf("e. %s: %d %s, want 400", name, status, body)
		}
	}

	status, body = sendRequest(t, userR, "POST", "/api/notifications/read", idsBody(append(rIDs[:100:100], rIDs[0])))
	var marked struct {
		Read []string `json:"read"`
	}
	if status != fiber.StatusOK || json.Unmarshal([]byte(body), &marked) != nil || len(marked.Read) != 100 {
		t.Errorf("e. 100 IDs plus a repeat: %d, %d IDs back; want 200 and 100", status, len(marked.Read))
	}

	oversized := `{"ids":["` + strings.Repeat("a", 9<<10) + `"]}`
	if status, body := sendRequest(t, userR, "POST", "/api/notifications/read", oversized); status != fiber.StatusRequestEntityTooLarge {
		t.Errorf("e. a 9 KiB body: %d %s, want 413", status, body)
	}

	//f. the list checks its pending ones: a rejected update comes back invalid and leaves both counts
	oldValidator := Validator
	t.Cleanup(func() { Validator = oldValidator })
	Validator = fakeValidator{find: func([]Notification) ([]bson.ObjectID, error) { return []bson.ObjectID{update}, nil }}

	status, page, body = list(user1, "/api/notifications")
	var entry map[string]any
	for _, n := range page.Notifications {

		if n["id"] == update.Hex() {
			entry = n
		}
	}

	if status != fiber.StatusOK || entry == nil || entry["status"] != string(StatusInvalid) {
		t.Errorf("f. the list: %d %s, want the pending update invalid", status, body)
	}

	want[TypePendingImageUpdate] = 0
	if unread, actionNeeded := counts(user1); !maps.Equal(unread, want) || actionNeeded != 1 {
		t.Errorf("f. after the list invalidated the update, unread counts %v and action needed %d, want %v and 1", unread, actionNeeded, want)
	}
}
