package library

import (
	"testing"
	"time"

	"g5d.dev/fotomi/internal/media"
	"g5d.dev/fotomi/internal/store"
)

func TestApplyMetadataDuration(t *testing.T) {
	uploaded := int64(1234)
	a := &store.Asset{}
	applyMetadata(a, media.Metadata{Duration: 2500 * time.Millisecond}, media.KindVideo, &uploaded)
	if a.Type != store.AssetTypeVideo || a.Duration == nil || *a.Duration != 2500 {
		t.Fatalf("video from file: %+v", a)
	}

	a = &store.Asset{}
	applyMetadata(a, media.Metadata{}, media.KindVideo, &uploaded)
	if a.Duration == nil || *a.Duration != 1234 {
		t.Fatalf("video from upload: %v", a.Duration)
	}

	a = &store.Asset{Type: store.AssetTypeImage}
	applyMetadata(a, media.Metadata{}, media.KindImage, &uploaded)
	if a.Duration != nil {
		t.Fatalf("image duration: %v", *a.Duration)
	}
}

func TestKeyedMutexReleasesEntries(t *testing.T) {
	k := keyedMutex{m: map[string]*keyedEntry{}}
	unlock := k.lock("a")
	unlock()
	if len(k.m) != 0 {
		t.Fatalf("expected no entries, got %d", len(k.m))
	}
}
