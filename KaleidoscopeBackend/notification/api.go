package notification

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	defaultPageLimit = 20
	maxPageLimit     = 100 //also the most IDs one mark-read request takes
	maxMarkReadBody  = 8 << 10
)

// parseKnownValues splits raw on commas, skipping empty segments, and returns
// an error naming the first value not in known.
func parseKnownValues[T ~string](raw string, known []T) ([]T, error) {

	var values []T
	for _, part := range strings.Split(raw, ",") {

		if part == "" {
			continue
		}

		value := T(part)
		if !slices.Contains(known, value) {
			return nil, fmt.Errorf("unknown value %q", part)
		}
		values = append(values, value)
	}
	return values, nil
}

// parseListQuery reads the list route's query params. A limit of 0 or none
// means defaultPageLimit, and one above maxPageLimit is cut to it.
func parseListQuery(c *fiber.Ctx) (listQuery, error) {

	var q listQuery
	var err error

	if q.filter.types, err = parseKnownValues(c.Query("type"), knownTypes); err != nil {
		return listQuery{}, fmt.Errorf("type: %w", err)
	}

	if q.filter.statuses, err = parseKnownValues(c.Query("status"), knownStatuses); err != nil {
		return listQuery{}, fmt.Errorf("status: %w", err)
	}

	switch read := c.Query("read"); read {
	case "":
	case "true", "false":
		isRead := read == "true"
		q.filter.read = &isRead
	default:
		return listQuery{}, fmt.Errorf("read: want true or false, got %q", read)
	}

	if cursor := c.Query("cursor"); cursor != "" {

		if q.after, err = bson.ObjectIDFromHex(cursor); err != nil {
			return listQuery{}, fmt.Errorf("cursor: %q is not a notification ID", cursor)
		}
	}

	q.limit = defaultPageLimit
	if raw := c.Query("limit"); raw != "" {

		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 0 {
			return listQuery{}, fmt.Errorf("limit: want a non-negative integer, got %q", raw)
		}

		if limit > 0 {
			q.limit = min(limit, maxPageLimit)
		}
	}
	return q, nil
}

// parseNotificationIDs parses raw as notification IDs, collapsing duplicates,
// and requires 1 to maxPageLimit of them.
func parseNotificationIDs(raw []string) ([]bson.ObjectID, error) {

	ids := make([]bson.ObjectID, 0, len(raw))
	for _, s := range raw {

		id, err := bson.ObjectIDFromHex(s)
		if err != nil {
			return nil, fmt.Errorf("%q is not a notification ID", s)
		}

		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}

	if len(ids) == 0 {
		return nil, errors.New("no notification IDs given")
	}

	if len(ids) > maxPageLimit {
		return nil, fmt.Errorf("%d notification IDs given, at most %d allowed", len(ids), maxPageLimit)
	}
	return ids, nil
}

// ListNotificationsHandler serves GET /api/notifications: one page of the
// caller's notifications, newest first, its pending ones checked first
// (checkPending).
func ListNotificationsHandler(c *fiber.Ctx) error {

	userID := c.Locals("UserID").(string)
	q, err := parseListQuery(c)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).SendString(err.Error())
	}

	page, err := listNotifications(c.UserContext(), userID, q)
	if errors.Is(err, errUnknownCursor) {
		return c.Status(fiber.StatusBadRequest).SendString(err.Error())
	}

	if err != nil {
		log.Printf("------ Warning: listing notifications for user [%s]: %s ------", userID, err)
		return c.Status(fiber.StatusInternalServerError).SendString("couldn't list notifications")
	}

	page.checkPending(c.UserContext(), userID)
	return c.JSON(page)
}

// NotificationCountsHandler serves GET /api/notifications/counts: how many of
// the caller's notifications are unread and not invalid, per type, and how
// many are pending, read or not.
func NotificationCountsHandler(c *fiber.Ctx) error {

	userID := c.Locals("UserID").(string)
	unread, err := countUnreadByType(c.UserContext(), userID)
	var actionNeeded int64
	if err == nil {
		actionNeeded, err = countActionNeeded(c.UserContext(), userID)
	}

	if err != nil {
		log.Printf("------ Warning: counting notifications for user [%s]: %s ------", userID, err)
		return c.Status(fiber.StatusInternalServerError).SendString("couldn't count notifications")
	}
	return c.JSON(fiber.Map{"unread": unread, "action_needed": actionNeeded})
}

// MarkReadHandler serves POST /api/notifications/read: marks the caller's
// notifications listed in the JSON body's ids read and answers with those
// IDs; ones that aren't the caller's are left out. The body is capped at
// maxMarkReadBody here, since the app's own limit is sized for zip uploads.
func MarkReadHandler(c *fiber.Ctx) error {

	userID := c.Locals("UserID").(string)
	raw := c.Body()
	if len(raw) > maxMarkReadBody {
		return c.Status(fiber.StatusRequestEntityTooLarge).SendString(fmt.Sprintf("the request body is over %d bytes", maxMarkReadBody))
	}

	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return c.Status(fiber.StatusBadRequest).SendString(`the body must be JSON like {"ids": ["<notification id>"]}`)
	}

	ids, err := parseNotificationIDs(body.IDs)
	if err != nil {
		return c.Status(fiber.StatusBadRequest).SendString(err.Error())
	}

	read, err := markRead(c.UserContext(), userID, ids, time.Now())
	if err != nil {
		log.Printf("------ Warning: marking notifications read for user [%s]: %s ------", userID, err)
		return c.Status(fiber.StatusInternalServerError).SendString("couldn't mark notifications read")
	}

	hexes := make([]string, len(read))
	for i, id := range read {
		hexes[i] = id.Hex()
	}
	return c.JSON(fiber.Map{"read": hexes})
}

// LiveImportKind names the kind of import a LiveImport is.
type LiveImportKind string

const LiveImportSync LiveImportKind = "sync"

// LiveImport is one running import as the API sends it. Kind, Origin and
// Started together identify the run.
type LiveImport struct {
	Kind    LiveImportKind `json:"kind"`
	Origin  string         `json:"origin"` //as in ImportReport
	Started time.Time      `json:"started"`
	Stats   ImportStats    `json:"stats"`
}

const liveImportsKey = "LiveImports"

// AddLiveImports adds imports to the ones GetLiveImports sends for this request.
// Every kind of import adds its own in a handler before GetLiveImports.
func AddLiveImports(c *fiber.Ctx, imports ...LiveImport) {
	added, _ := c.Locals(liveImportsKey).([]LiveImport)
	c.Locals(liveImportsKey, append(added, imports...))
}

// GetLiveImports serves GET /api/notifications/liveimports: the running imports
// the handlers before it added, oldest first. Each of those must add only the
// caller's.
func GetLiveImports(c *fiber.Ctx) error {

	added, _ := c.Locals(liveImportsKey).([]LiveImport)
	imports := append([]LiveImport{}, added...) //never nil, so none is [] and not null
	slices.SortStableFunc(imports, func(a, b LiveImport) int { return a.Started.Compare(b.Started) })
	return c.JSON(fiber.Map{"imports": imports})
}
