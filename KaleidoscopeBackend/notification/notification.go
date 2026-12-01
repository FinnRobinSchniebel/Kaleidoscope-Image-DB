package notification

import (
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Type is the kind of a notification; its payload decodes by it.
type Type string

const (
	TypeImportReport       Type = "import_report"
	TypeSuggestedMerge     Type = "suggested_merge"
	TypePendingImageUpdate Type = "pending_image_update"
)

var knownTypes = []Type{TypeImportReport, TypeSuggestedMerge, TypePendingImageUpdate}

// Status is the decision state of a notification that waits on the user.
// Receipts have none.
type Status string

const (
	StatusPending  Status = "pending"
	StatusCombined Status = "combined"
	StatusAccepted Status = "accepted"
	StatusDeclined Status = "declined"
	StatusInvalid  Status = "invalid"
)

var knownStatuses = []Status{StatusPending, StatusCombined, StatusAccepted, StatusDeclined, StatusInvalid}

// Notification is the stored envelope. Decoding it goes through UnmarshalBSON,
// since the driver can't pick Payload's struct on its own.
type Notification struct {
	ID        bson.ObjectID `json:"id" bson:"_id,omitempty"`
	UserID    string        `json:"user_id" bson:"user_id"`
	Type      Type          `json:"type" bson:"type"`
	CreatedAt time.Time     `json:"created_at" bson:"created_at"`
	UpdatedAt time.Time     `json:"updated_at" bson:"updated_at"`
	ReadAt    time.Time     `json:"read_at,omitzero" bson:"read_at,omitempty"` //absent until read
	Status    Status        `json:"status,omitempty" bson:"status,omitempty"`
	Payload   Payload       `json:"payload" bson:"payload"`
}

// Payload is a notification body. Only this package's types implement it.
type Payload interface {
	envelope() envelopeInfo
}

// envelopeInfo is what a payload decides about its own notification.
type envelopeInfo struct {
	typ        Type
	status     Status
	startsRead bool
}

func newNotification(userID string, p Payload, now time.Time) Notification {
	info := p.envelope()
	n := Notification{
		UserID:    userID,
		Type:      info.typ,
		CreatedAt: now,
		UpdatedAt: now,
		Status:    info.status,
		Payload:   p,
	}
	if info.startsRead {
		n.ReadAt = now
	}
	return n
}

// UnmarshalBSON decodes a stored notification, its payload by Type; an unknown
// type is an error. n is only changed when the whole decode succeeds.
func (n *Notification) UnmarshalBSON(data []byte) error {

	type Fields Notification //has no UnmarshalBSON, so decoding it doesn't recurse
	var stored struct {
		Fields  `bson:",inline"` //must stay exported: the driver skips an unexported embedded field
		Payload bson.Raw         `bson:"payload"`
	}
	if err := bson.Unmarshal(data, &stored); err != nil {
		return err
	}

	var payload Payload
	var err error
	switch stored.Type {
	case TypeImportReport:
		var report ImportReport
		err = bson.Unmarshal(stored.Payload, &report)
		payload = &report
	case TypeSuggestedMerge:
		var merge SuggestedMerge
		err = bson.Unmarshal(stored.Payload, &merge)
		payload = merge
	case TypePendingImageUpdate:
		var update PendingImageUpdate
		err = bson.Unmarshal(stored.Payload, &update)
		payload = update
	default:
		return fmt.Errorf("unknown notification type %q", stored.Type)
	}

	if err != nil {
		return fmt.Errorf("decoding %s payload: %w", stored.Type, err)
	}

	*n = Notification(stored.Fields)
	n.Payload = payload
	return nil
}
