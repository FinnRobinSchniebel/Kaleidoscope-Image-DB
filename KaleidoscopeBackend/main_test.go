package main

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestRequestValuesOutliveTheRequest(t *testing.T) {

	app := fiber.New(appConfig)
	var kept []string
	app.Post("/api/service/:name/sync", func(c *fiber.Ctx) error {
		kept = append(kept, c.Params("name"))
		return c.SendStatus(fiber.StatusOK)
	})

	//the later paths are at most as long as the first, so they fit into the memory it used
	for range 20 {
		for _, target := range []string{"/api/service/pixiv/sync", "/api/notifications", "/api/imagesets?ids=1"} {

			resp, err := app.Test(httptest.NewRequest("POST", target, nil))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		}
	}

	if len(kept) != 20 {
		t.Fatalf("%d names kept, want 20", len(kept))
	}

	for i, name := range kept {
		if name != "pixiv" {
			t.Errorf("the name kept from sync request %d reads %q after later requests, want \"pixiv\"", i+1, name)
		}
	}
}
