package notification

import (
	"encoding/json"
	"io"
	"maps"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
)

func TestGetLiveImports(t *testing.T) {

	started := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	add := func(imports ...LiveImport) fiber.Handler {
		return func(c *fiber.Ctx) error {
			AddLiveImports(c, imports...)
			return c.Next()
		}
	}
	newest := LiveImport{Kind: LiveImportSync, Origin: "newest", Started: started.Add(2 * time.Minute)}
	oldest := LiveImport{Kind: LiveImportSync, Origin: "oldest", Started: started, Stats: ImportStats{Added: 1, Updated: 2, Pending: 3, Skipped: 4, Failed: 5, Missing: 6, Unchanged: 7}}
	middle := LiveImport{Kind: "other", Origin: "middle", Started: started.Add(time.Minute)}

	app := fiber.New()
	app.Get("/two", add(newest, oldest), add(middle), GetLiveImports)
	app.Get("/none", add(), GetLiveImports)
	app.Get("/alone", GetLiveImports)
	get := func(target string) string {

		t.Helper()
		resp, err := app.Test(httptest.NewRequest("GET", target, nil), -1)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != fiber.StatusOK {
			t.Fatalf("%s: %d %s, %v", target, resp.StatusCode, body, err)
		}
		return string(body)
	}

	for _, target := range []string{"/none", "/alone"} {
		if got := get(target); got != `{"imports":[]}` {
			t.Errorf("%s: %s, want an empty list", target, got)
		}
	}

	var got struct {
		Imports []map[string]any `json:"imports"`
	}
	//asked twice, since nothing may carry over from one request to the next
	for range 2 {

		got.Imports = nil
		if err := json.Unmarshal([]byte(get("/two")), &got); err != nil {
			t.Fatal(err)
		}

		var origins []string
		for _, live := range got.Imports {
			origins = append(origins, live["origin"].(string))
		}
		if want := []string{"oldest", "middle", "newest"}; !slices.Equal(origins, want) {
			t.Fatalf("imports %v, want %v", origins, want)
		}
	}

	first := got.Imports[0]
	if keys := slices.Sorted(maps.Keys(first)); !slices.Equal(keys, []string{"kind", "origin", "started", "stats"}) {
		t.Errorf("an import has the fields %v", keys)
	}

	if first["kind"] != "sync" || first["started"] != "2026-12-28T09:00:00Z" {
		t.Errorf("kind %v, started %v", first["kind"], first["started"])
	}

	wantStats := map[string]any{"added": 1.0, "updated": 2.0, "pending": 3.0, "skipped": 4.0, "failed": 5.0, "missing": 6.0, "unchanged": 7.0}
	if stats := first["stats"].(map[string]any); !maps.Equal(stats, wantStats) {
		t.Errorf("stats %v, want %v", stats, wantStats)
	}
}
