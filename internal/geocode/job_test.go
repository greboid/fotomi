package geocode

import (
	"context"
	"path/filepath"
	"testing"
	"time"
	"uuid"

	"g5d.dev/fotomi/internal/store"
)

func TestJob(t *testing.T) {
	dir := t.TempDir()
	writeTestData(t, dir)
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	user, err := s.CreateUser(ctx, "a@example.com", "A", "sub", false)
	if err != nil {
		t.Fatal(err)
	}
	create := func(lat, lon *float64) *store.Asset {
		a, err := s.CreateAsset(ctx, &store.Asset{
			ID: uuid.NewV4().String(), OwnerID: user.ID, Type: store.AssetTypeImage, Checksum: []byte(uuid.NewV4().String()), SHA256: []byte{},
			FileCreatedAt: time.Now(), FileModifiedAt: time.Now(), LocalDateTime: time.Now(), Latitude: lat, Longitude: lon,
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	lat, lon, seaLat := 51.5, -0.1, 10.0
	london, sea, none := create(&lat, &lon), create(&seaLat, &seaLat), create(nil, nil)

	j := NewJob(s, dir, "")
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		j.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		pending, err := s.AssetsNeedingGeocoding(context.Background(), 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) == 0 && j.Ready() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("assets still pending: %+v", pending)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	for _, tt := range []struct {
		asset *store.Asset
		city  string
	}{{london, "London"}, {sea, ""}, {none, ""}} {
		a, err := s.AssetByID(context.Background(), tt.asset.ID)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if a.City != nil {
			got = *a.City
		}
		if got != tt.city {
			t.Errorf("asset at %v,%v: city %q, want %q", a.Latitude, a.Longitude, got, tt.city)
		}
		if tt.city != "" && (a.Country == nil || *a.Country != "United Kingdom" || a.UpdateID == tt.asset.UpdateID) {
			t.Errorf("geocoded asset: country %v, update ID changed %v", a.Country, a.UpdateID != tt.asset.UpdateID)
		}
	}
}
