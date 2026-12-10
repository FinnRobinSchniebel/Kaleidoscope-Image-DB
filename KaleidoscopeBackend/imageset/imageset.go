package imageset

import (
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// SourceTag holds a single tag as imported from a source. EN is a translation
// (only populated when the source actually provides one); Default is the
// source's own untranslated tag and is always populated.
type SourceTag struct {
	EN      string `json:"en,omitempty" bson:"en,omitempty" form:"en"`
	Default string `json:"default" bson:"default" form:"default"`
}

// canonical is the tag's translation-independent identity, used to detect
// whether two SourceTags refer to the same underlying tag.
func (t SourceTag) canonical() string {
	return NormalizeTagText(t.Default)
}

// NormalizeTagText is the shared tag-identity transform (lowercase, trimmed)
// so casing/whitespace differences don't produce distinct identities.
func NormalizeTagText(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// ImageChangeState is where a source's image-change check stands. A document
// without the field decodes to ImageChangeNone, and none may also be stored as "".
type ImageChangeState string

const (
	ImageChangeNone     ImageChangeState = ""
	ImageChangePending  ImageChangeState = "pending"
	ImageChangeDeclined ImageChangeState = "declined"
)

type SourceInfo struct {
	Name              string           `json:"name" bson:"name" form:"name"`
	ID                string           `json:"id" bson:"id" form:"id"`                                                                     // ID of source itself (created by DB)
	Title             string           `json:"title" bson:"title" form:"title"`                                                            // Title of work at source
	Description       string           `json:"description" bson:"description" form:"description"`                                          //imported description, preserved even if the set's Description is edited
	SourceAuthor      string           `json:"source_author" bson:"source_author" form:"source_author"`                                    //the authors name at this source
	AttributedTo      []bson.ObjectID  `json:"attributed_to" bson:"attributed_to" form:"attributed_to"`                                    //IDs of the set's images from this source, in the source's own page order
	SourceID          string           `json:"source_id" bson:"source_id" form:"source_id"`                                                // id of art WORK at the source
	AuthorID          string           `json:"author_id" bson:"author_id" form:"author_id"`                                                //id the author user was assigned
	Tags              []SourceTag      `json:"tags" bson:"tags" form:"tags"`                                                               //tags provided at the source
	Date              time.Time        `json:"date" bson:"date" form:"date"`                                                               //date reported by source; on Pixiv tracks last edit, not original post
	LastChecked       time.Time        `json:"last_checked" bson:"last_checked" form:"last_checked"`                                       //last time this source was polled for changes
	LastImageUpdate   time.Time        `json:"last_image_update" bson:"last_image_update" form:"last_image_update"`                        //our time of this source's last change to the set's images
	LastAppliedUpdate time.Time        `json:"last_applied_update" bson:"last_applied_update" form:"last_applied_update"`                  //our time of this source's last change to the set's metadata or images
	ImageChangeState  ImageChangeState `json:"image_change_state,omitempty" bson:"image_change_state,omitempty" form:"image_change_state"` //pending or declined while an image change found at the source is unresolved
	SourceMissing     bool             `json:"source_missing" bson:"source_missing" form:"source_missing"`                                 //true when the source could not be fetched; existing data is left untouched
	Untracked         bool             `json:"untracked,omitempty" bson:"untracked,omitempty" form:"untracked"`                            //no sync keeps this source current: a zip copy not synced yet, or a work that left the service's bookmarks
}

// info regarding the images location on the DB and current state
type ImageInfo struct {
	ID            bson.ObjectID `json:"id" bson:"id" form:"id"` //stable across inserts and reorders; sources attribute images by it
	Name          string        `json:"images" bson:"images" form:"images"`
	LowResName    string        `json:"low_images" bson:"low_images" form:"low_images"`
	IsImageActive bool          `json:"active,omitempty" bson:"active,omitempty" form:"active"`
	ImageHashes   `bson:",inline"`
	Width         int `json:"width" bson:"width" form:"width"`
	Height        int `json:"height" bson:"height" form:"height"`
}

type ImageSetMongo struct {
	ID               bson.ObjectID   `json:"id,omitempty" bson:"_id,omitempty" form:"id,omitempty"`
	Title            string          `json:"title" bson:"title,omitempty" form:"title"`
	Tags             []string        `json:"tags" bson:"tags" form:"tags"`
	Sources          []SourceInfo    `json:"sources" bson:"sources,omitempty" form:"sources"`
	Authors          []string        `json:"authors" bson:"authors,omitempty" form:"authors"`
	Path             string          `json:"path" bson:"path,omitempty" form:"path"`
	Image            []ImageInfo     `json:"images,omitempty" bson:"images,omitempty" form:"images"`
	AutoTags         []bson.ObjectID `json:"autotags" bson:"autotags" form:"autotags"`
	TagRuleOverrides []string        `json:"tag_rule_overrides" bson:"tag_rule_overrides,omitempty" form:"tag_rule_overrides"`
	Itype            string          `json:"type" bson:"type,omitempty" form:"type"`
	Description      string          `json:"description" bson:"description,omitempty" form:"description"`
	Other            string          `json:"other" bson:"other,omitempty" form:"other"`
	KscopeUserId     string          `json:"kscope_userid" bson:"kscope_userid" form:"kscope_userid"`
	DateAdded        time.Time       `json:"date_added" bson:"date_added" form:"date_added"`
	ThumbNail        string          `json:"thumbnail" bson:"thumbnail" form:"thumbnail"` //rendered 256x256 image path
	// API will send file as well but it will not be placed in the struct: `json: media`

}

func CleanImagSetForFrontEnd(iSet ...ImageSetMongo) []ImageSetMongo {
	for index, _ := range iSet {
		iSet[index].Image = nil
		//iSet[index].LowImage = nil
		//iSet[index].IsImageActive = nil
		iSet[index].Path = ""
	}
	return iSet
}

// JoinDescriptions appends next to current after a blank line; an empty side
// is dropped.
func JoinDescriptions(current, next string) string {

	if next == "" {
		return current
	}

	if current == "" {
		return next
	}

	return current + "\n\n" + next
}

// DeriveFromSources fills an empty Title and Description from the set's
// Sources and rebuilds Authors from them (see deriveAuthors). Sources' own
// Descriptions must already be set.
func DeriveFromSources(a *ImageSetMongo) {

	if a.Title == "" {
		for _, s := range a.Sources {
			if s.Title != "" {
				a.Title = s.Title
				break
			}
		}
	}

	deriveAuthors(a)

	if a.Description == "" {
		for _, s := range a.Sources {
			a.Description = JoinDescriptions(a.Description, s.Description)
		}
	}
}

// authorKnown reports whether name is a real author; unknownAuthor counts as empty.
func authorKnown(name string) bool {
	return name != "" && name != unknownAuthor
}

// deriveAuthors sets set.Authors to its sources' known authors, each once in
// source order, or to unknownAuthor when there are none. Reports whether it changed.
func deriveAuthors(set *ImageSetMongo) bool {

	authors := []string{}
	for _, s := range set.Sources {
		if authorKnown(s.SourceAuthor) && !slices.Contains(authors, s.SourceAuthor) {
			authors = append(authors, s.SourceAuthor)
		}
	}

	if len(authors) == 0 {
		authors = []string{unknownAuthor}
	}

	if slices.Equal(set.Authors, authors) {
		return false
	}

	set.Authors = authors

	return true
}

// AppendSource adds source to a set that already has at least one source,
// appending description to the set's Description after a blank-line gap
// rather than overwriting it.
func AppendSource(a *ImageSetMongo, source SourceInfo, description string) {
	source.Description = description
	a.Sources = append(a.Sources, source)
	a.Description = JoinDescriptions(a.Description, description)
}

// UpdateSourceDescription updates only Sources[i].Description, leaving the
// set's own Description untouched.
func UpdateSourceDescription(a *ImageSetMongo, i int, description string) {
	a.Sources[i].Description = description
}

// SameSource reports whether a and b are the same source: same Name and
// SourceID.
func SameSource(a, b SourceInfo) bool {
	return a.Name == b.Name && a.SourceID == b.SourceID
}

var errBrokenAttribution = errors.New("image attribution is broken")

// checkAttribution enforces that every image has a source: image IDs are
// non-zero and unique, every image is attributed to at least one source, every
// attributed ID is an image of the set, and no source lists an ID twice. A
// source with nothing attributed is allowed.
func (set *ImageSetMongo) checkAttribution() error {
	attributed := make(map[bson.ObjectID]bool, len(set.Image))
	for _, img := range set.Image {

		if img.ID.IsZero() {
			return fmt.Errorf("%w: an image has no ID", errBrokenAttribution)
		}

		if _, seen := attributed[img.ID]; seen {
			return fmt.Errorf("%w: image %s appears twice", errBrokenAttribution, img.ID.Hex())
		}
		attributed[img.ID] = false
	}
	for _, src := range set.Sources {
		listed := make(map[bson.ObjectID]bool, len(src.AttributedTo))

		for _, id := range src.AttributedTo {

			if listed[id] {
				return fmt.Errorf("%w: source %s/%s lists image %s twice", errBrokenAttribution, src.Name, src.SourceID, id.Hex())
			}

			listed[id] = true
			if _, inSet := attributed[id]; !inSet {
				return fmt.Errorf("%w: source %s/%s attributes image %s, which isn't in the set", errBrokenAttribution, src.Name, src.SourceID, id.Hex())
			}

			attributed[id] = true
		}
	}
	for _, img := range set.Image {

		if !attributed[img.ID] {
			return fmt.Errorf("%w: image %s has no source", errBrokenAttribution, img.ID.Hex())
		}
	}
	return nil
}

// UploadSourceName names the source of files that don't say where they came from.
const UploadSourceName = "upload"

// NormalizeSourceName returns name in its stored form: trimmed and lowercased,
// or UploadSourceName when empty.
func NormalizeSourceName(name string) string {

	if name = strings.ToLower(strings.TrimSpace(name)); name == "" {
		return UploadSourceName
	}
	return name
}

func PrintISet(a *ImageSetMongo) {
	log.Printf("%s", ImageSetToString(*a))
}

func ImageSetToString(a ImageSetMongo) string {
	var sb strings.Builder

	sb.WriteString("====================================\n")
	sb.WriteString(fmt.Sprintf("ID: %s\n", a.ID.Hex()))
	sb.WriteString(fmt.Sprintf("Title: %s\n", a.Title))
	sb.WriteString(fmt.Sprintf("Path: %s\n", a.Path))
	sb.WriteString(fmt.Sprintf("Type: %s\n", a.Itype))
	sb.WriteString(fmt.Sprintf("Description: %s\n", a.Description))
	sb.WriteString(fmt.Sprintf("Other: %s\n", a.Other))
	sb.WriteString(fmt.Sprintf("KscopeUserId: %s\n", a.KscopeUserId))
	sb.WriteString(fmt.Sprintf("DateAdded: %s\n", a.DateAdded.Format(time.RFC3339)))

	// Tags
	sb.WriteString("\nTags:\n")
	for _, tag := range a.Tags {
		sb.WriteString(fmt.Sprintf(" - %s\n", tag))
	}

	// AutoTags
	sb.WriteString("\nAutoTags:\n")
	for _, tag := range a.AutoTags {
		sb.WriteString(fmt.Sprintf(" - %s\n", tag.Hex()))
	}

	// TagRuleOverrides
	sb.WriteString("\nTagRuleOverrides:\n")
	for _, tag := range a.TagRuleOverrides {
		sb.WriteString(fmt.Sprintf(" - %s\n", tag))
	}

	// Authors
	sb.WriteString("\nAuthors:\n")
	for _, author := range a.Authors {
		sb.WriteString(fmt.Sprintf(" - %s\n", author))
	}

	// Sources
	sb.WriteString("\nSources:\n")
	for _, source := range a.Sources {
		sb.WriteString(SourcesToString(source))
	}

	// Images
	sb.WriteString("\nImages:\n")
	for _, img := range a.Image {
		sb.WriteString(ImageToString(img))
	}

	sb.WriteString("====================================\n")

	return sb.String()
}

func SourcesToString(a SourceInfo) string {
	var sb strings.Builder

	sb.WriteString("------------------------------------\n")
	sb.WriteString(fmt.Sprintf("Source Name: %s\n", a.Name))
	sb.WriteString(fmt.Sprintf("Source DB ID: %s\n", a.ID))
	sb.WriteString(fmt.Sprintf("Title At Source: %s\n", a.Title))
	sb.WriteString(fmt.Sprintf("Description: %s\n", a.Description))
	sb.WriteString(fmt.Sprintf("Source Author: %s\n", a.SourceAuthor))
	sb.WriteString(fmt.Sprintf("SourceID: %s\n", a.SourceID))
	sb.WriteString(fmt.Sprintf("AuthorID: %s\n", a.AuthorID))
	sb.WriteString(fmt.Sprintf("Date: %s\n", a.Date.Format(time.RFC3339)))

	sb.WriteString("Tags:\n")

	for _, tag := range a.Tags {

		if tag.EN != "" {
			sb.WriteString(fmt.Sprintf("   - %s (%s)\n", tag.EN, tag.Default))
		} else {
			sb.WriteString(fmt.Sprintf("   - %s\n", tag.Default))
		}
	}

	sb.WriteString("AttributedTo (image IDs):\n")
	for _, id := range a.AttributedTo {
		sb.WriteString(fmt.Sprintf("   - %s\n", id.Hex()))
	}

	return sb.String()
}

// ImageToString formats an image for logs, with each hash cut to its first 8 bytes.
func ImageToString(a ImageInfo) string {
	return fmt.Sprintf(
		"------------------------------------\nImage ID: %s\nImage Name: %s\nLowRes Name: %s\nActive: %t\nSize: %dx%d\nPixel Hash: %.8x\nPDQ Hash: %.8x\n",
		a.ID.Hex(),
		a.Name,
		a.LowResName,
		a.IsImageActive,
		a.Width,
		a.Height,
		a.Pixel,
		a.PDQ,
	)
}
