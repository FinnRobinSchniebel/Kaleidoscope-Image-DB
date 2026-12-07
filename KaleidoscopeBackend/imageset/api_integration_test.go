//go:build integration

package imageset

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGetImageInfoSendsDayOnlyMarker(t *testing.T) {

	useTestDatabase(t, fakeTagger{})
	const user = "user-day-only"
	set := ImageSetMongo{
		ID:           bson.NewObjectID(),
		KscopeUserId: user,
		Title:        "dated",
		Image:        []ImageInfo{{ID: bson.NewObjectID(), Name: "page.png"}},
		AutoTags:     []bson.ObjectID{},
		Sources: []SourceInfo{
			{Name: "zip", SourceID: "1", Date: DayOnlyDate(time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC))},
			{Name: "pixiv", SourceID: "2", Date: time.Date(2026, 10, 18, 9, 12, 12, 0, time.UTC)},
		},
	}
	insertSets(t, set)

	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("UserID", user)
		return c.Next()
	})
	app.Get("/api/getimagedata", GetImageInfo)

	resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/api/getimagedata?ids="+set.ID.Hex(), nil), -1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}

	var got struct {
		Imagesets []struct {
			Sources []struct {
				Name string `json:"name"`
				Date string `json:"date"`
			} `json:"sources"`
		} `json:"imagesets"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}

	if len(got.Imagesets) != 1 || len(got.Imagesets[0].Sources) != 2 {
		t.Fatalf("want one set with two sources, got %s", body)
	}

	dates := make(map[string]string)
	for _, src := range got.Imagesets[0].Sources {
		dates[src.Name] = src.Date
	}

	if want := "2026-10-18T00:17:00.017Z"; dates["zip"] != want {
		t.Errorf("day-only date sent as %q, want %q: the frontend detects day-only dates by this exact UTC time, so a marker change must update the frontend too", dates["zip"], want)
	}

	if want := "2026-10-18T09:12:12Z"; dates["pixiv"] != want {
		t.Errorf("exact date sent as %q, want %q", dates["pixiv"], want)
	}
}
