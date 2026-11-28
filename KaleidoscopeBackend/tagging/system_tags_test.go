package tagging

import (
	"testing"

	"Kaleidoscopedb/Backend/KaleidoscopeBackend/imageset"
	"Kaleidoscopedb/Backend/KaleidoscopeBackend/services"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestIsUntracked(t *testing.T) {

	const user, registered, unregistered = "untracked-rule-user", "untracked-rule-tracked", "untracked-rule-offline"
	services.DefaultScheduler.RegisterService(registered, services.ServiceConfig{})
	if err := services.DefaultScheduler.AddUser(registered, user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { services.DefaultScheduler.RemoveUser(registered, user) })

	a, b := bson.NewObjectID(), bson.NewObjectID()
	image := func(id bson.ObjectID, active bool) imageset.ImageInfo {
		return imageset.ImageInfo{ID: id, IsImageActive: active}
	}
	source := func(name string, untracked, missing bool, ids ...bson.ObjectID) imageset.SourceInfo {
		return imageset.SourceInfo{Name: name, Untracked: untracked, SourceMissing: missing, AttributedTo: ids}
	}
	tracked := func(ids ...bson.ObjectID) imageset.SourceInfo { return source(registered, false, false, ids...) }
	flagged := func(ids ...bson.ObjectID) imageset.SourceInfo { return source(registered, true, false, ids...) }

	tests := []struct {
		name    string
		sources []imageset.SourceInfo
		images  []imageset.ImageInfo
		want    bool
	}{
		{"a: no sources, an active image", nil, []imageset.ImageInfo{image(a, true)}, true},
		{"b: no sources, no images", nil, nil, true},
		{"c: a tracked source attributes every active image", []imageset.SourceInfo{tracked(a)}, []imageset.ImageInfo{image(a, true)}, false},
		{"d: only a flagged source", []imageset.SourceInfo{flagged(a)}, []imageset.ImageInfo{image(a, true)}, true},
		{"e: only an unregistered service's source", []imageset.SourceInfo{source(unregistered, false, false, a)}, []imageset.ImageInfo{image(a, true)}, true},
		{"f: one image only from a flagged source", []imageset.SourceInfo{tracked(a), flagged(b)}, []imageset.ImageInfo{image(a, true), image(b, true)}, true},
		{"g: the flagged source's image is also tracked", []imageset.SourceInfo{tracked(a, b), flagged(b)}, []imageset.ImageInfo{image(a, true), image(b, true)}, false},
		{"h: only an inactive image is from a flagged source", []imageset.SourceInfo{tracked(a), flagged(b)}, []imageset.ImageInfo{image(a, true), image(b, false)}, false},
		{"i: no active images, a tracked source", []imageset.SourceInfo{tracked(a)}, []imageset.ImageInfo{image(a, false)}, false},
		{"j: no active images, only a flagged source", []imageset.SourceInfo{flagged(a)}, []imageset.ImageInfo{image(a, false)}, true},
		{"k: a missing source still tracks", []imageset.SourceInfo{source(registered, false, true, a)}, []imageset.ImageInfo{image(a, true)}, false},
	}

	for _, tt := range tests {

		set := imageset.ImageSetMongo{Sources: tt.sources, Image: tt.images}
		if got := isUntracked(user, &set); got != tt.want {
			t.Errorf("%s: isUntracked = %t, want %t", tt.name, got, tt.want)
		}
	}
}
