package api

import (
	"net/http"
	"slices"
	"testing"

	"g5d.dev/fotomi/internal/geocode"
)

type fakeGeocoder struct{ notified int }

func (f *fakeGeocoder) Ready() bool { return true }
func (f *fakeGeocoder) Notify()     { f.notified++ }
func (f *fakeGeocoder) Lookup(lat, lon float64) (geocode.Place, bool) {
	if lat > 51 && lat < 52 {
		return geocode.Place{City: "London", State: "England", Country: "United Kingdom"}, true
	}
	return geocode.Place{}, false
}

func TestAlbums(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("a@example.com")
	var a, b, c uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-02-01T00:00:00.000Z", &b)
	ts.upload("c.jpg", testJPEG(t, 30), "2024-03-01T00:00:00.000Z", &c)

	var album albumDTO
	if code := ts.do(http.MethodPost, "/api/albums", map[string]any{"albumName": "Trip", "assetIds": []string{b.ID, a.ID}}, &album); code != http.StatusCreated {
		t.Fatalf("create album: %d", code)
	}
	if album.AssetCount != 2 || album.AlbumThumbnailAssetID == nil || *album.AlbumThumbnailAssetID != b.ID ||
		len(album.AlbumUsers) != 1 || album.AlbumUsers[0].Role != "owner" || album.StartDate == nil ||
		*album.StartDate != "2024-01-01T00:00:00.000Z" || *album.EndDate != "2024-02-01T00:00:00.000Z" {
		t.Fatalf("created album: %+v", album)
	}

	var results []bulkIDResponse
	ts.do(http.MethodPut, "/api/albums/"+album.ID+"/assets", map[string]any{"ids": []string{c.ID, a.ID, "missing"}}, &results)
	if len(results) != 3 || !results[0].Success || results[1].Error != "duplicate" || results[2].Error != "no_permission" {
		t.Errorf("add assets: %+v", results)
	}

	var albums []albumDTO
	ts.do(http.MethodGet, "/api/albums?assetId="+c.ID, nil, &albums)
	if len(albums) != 1 || albums[0].ID != album.ID || albums[0].AssetCount != 3 {
		t.Errorf("albums containing c: %+v", albums)
	}
	if ts.do(http.MethodGet, "/api/albums?shared=true&isShared=true", nil, &albums); len(albums) != 0 {
		t.Errorf("shared albums: %+v", albums)
	}

	var buckets []timeBucketDTO
	ts.do(http.MethodGet, "/api/timeline/buckets?albumId="+album.ID, nil, &buckets)
	if len(buckets) != 3 {
		t.Errorf("album buckets: %+v", buckets)
	}

	if code := ts.do(http.MethodPatch, "/api/albums/"+album.ID, map[string]any{"albumThumbnailAssetId": "nope"}, nil); code != http.StatusBadRequest {
		t.Errorf("invalid thumbnail: %d", code)
	}
	if code := ts.do(http.MethodPatch, "/api/albums/"+album.ID, map[string]any{"albumName": "Holiday", "description": "Sun", "order": "asc"}, &album); code != http.StatusOK ||
		album.AlbumName != "Holiday" || album.Description != "Sun" || album.Order != "asc" {
		t.Errorf("update album: %d %+v", code, album)
	}

	ts.do(http.MethodDelete, "/api/albums/"+album.ID+"/assets", map[string]any{"ids": []string{b.ID, b.ID}}, &results)
	if len(results) != 2 || !results[0].Success || results[1].Error != "duplicate" {
		t.Errorf("remove assets: %+v", results)
	}
	ts.do(http.MethodGet, "/api/albums/"+album.ID, nil, &album)
	if album.AssetCount != 2 || album.AlbumThumbnailAssetID == nil || *album.AlbumThumbnailAssetID != c.ID {
		t.Errorf("album after removing its thumbnail: %+v", album)
	}

	// Deleting an asset removes it from the album.
	ts.do(http.MethodDelete, "/api/assets", map[string]any{"ids": []string{c.ID}, "force": true}, nil)
	ts.do(http.MethodGet, "/api/albums/"+album.ID, nil, &album)
	if album.AssetCount != 1 || album.AlbumThumbnailAssetID == nil || *album.AlbumThumbnailAssetID != a.ID {
		t.Errorf("album after deleting an asset: %+v", album)
	}

	var res struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	ts.do(http.MethodPut, "/api/albums/assets", map[string]any{"albumIds": []string{album.ID}, "assetIds": []string{a.ID}}, &res)
	if res.Success || res.Error != "duplicate" {
		t.Errorf("add existing asset to albums: %+v", res)
	}
	ts.do(http.MethodPut, "/api/albums/assets", map[string]any{"albumIds": []string{album.ID}, "assetIds": []string{b.ID}}, &res)
	if !res.Success {
		t.Errorf("add asset to albums: %+v", res)
	}

	if code := ts.do(http.MethodPut, "/api/albums/"+album.ID+"/users", map[string]any{"albumUsers": []any{}}, nil); code != http.StatusBadRequest {
		t.Errorf("share album: %d", code)
	}

	var stats map[string]int
	ts.do(http.MethodGet, "/api/albums/statistics", nil, &stats)
	if stats["owned"] != 1 || stats["notShared"] != 1 || stats["shared"] != 0 {
		t.Errorf("statistics: %v", stats)
	}

	ts.loginAs("b@example.com")
	if code := ts.do(http.MethodGet, "/api/albums/"+album.ID, nil, nil); code != http.StatusBadRequest {
		t.Errorf("other user's album: %d", code)
	}
	if code := ts.do(http.MethodDelete, "/api/albums/"+album.ID, nil, nil); code != http.StatusBadRequest {
		t.Errorf("delete other user's album: %d", code)
	}
}

func TestAlbumSync(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("sync@example.com")
	var a, b uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &b)
	var album albumDTO
	ts.do(http.MethodPost, "/api/albums", map[string]any{"albumName": "Trip", "assetIds": []string{a.ID}}, &album)

	types := map[string]any{"types": []string{"AssetsV2", "AlbumsV2", "AlbumUsersV1", "AlbumToAssetsV1"}}
	lines := ts.stream(types)
	got := lineTypes(lines)
	for _, want := range []string{"AlbumV2", "AlbumUserV1", "AlbumToAssetV1"} {
		if !slices.Contains(got, want) {
			t.Fatalf("first sync missing %s: %v", want, got)
		}
	}
	for _, l := range lines {
		if l.Type == "AlbumUserV1" && (l.Data["userId"] != user.ID || l.Data["role"] != "owner") {
			t.Errorf("album user: %+v", l.Data)
		}
	}
	ts.ackAll(lines)

	ts.do(http.MethodPut, "/api/albums/"+album.ID+"/assets", map[string]any{"ids": []string{b.ID}}, nil)
	ts.do(http.MethodDelete, "/api/albums/"+album.ID+"/assets", map[string]any{"ids": []string{a.ID}}, nil)
	lines = ts.stream(types)
	got = lineTypes(lines)
	if !slices.Contains(got, "AlbumToAssetDeleteV1") || !slices.Contains(got, "AlbumToAssetV1") || slices.Contains(got, "AlbumUserV1") {
		t.Fatalf("second sync: %v", got)
	}
	ts.ackAll(lines)

	ts.do(http.MethodDelete, "/api/albums/"+album.ID, nil, nil)
	lines = ts.stream(types)
	if got = lineTypes(lines); !slices.Contains(got, "AlbumDeleteV1") {
		t.Fatalf("sync after deleting album: %v", got)
	}
}

func TestMap(t *testing.T) {
	geo := &fakeGeocoder{}
	ts := newTestServer(t, func(c *Config) {
		c.MapLightStyle, c.MapDarkStyle = "https://tiles.example/light.json", "https://tiles.example/dark.json"
		c.Geocoder = geo
	})
	ts.loginAs("a@example.com")
	var a, b uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &b)

	var features map[string]any
	ts.do(http.MethodGet, "/api/server/features", nil, &features)
	if features["map"] != true || features["reverseGeocoding"] != true {
		t.Errorf("features: %v", features)
	}

	if code := ts.do(http.MethodPut, "/api/assets/"+a.ID, map[string]any{"latitude": 51.5}, nil); code != http.StatusBadRequest {
		t.Errorf("latitude without longitude: %d", code)
	}
	if code := ts.do(http.MethodPut, "/api/assets/"+a.ID, map[string]any{"latitude": 51.5, "longitude": -0.12}, nil); code != http.StatusOK || geo.notified != 1 {
		t.Errorf("set coordinates: %d, notified %d", code, geo.notified)
	}

	var markers []mapMarkerDTO
	ts.do(http.MethodGet, "/api/map/markers", nil, &markers)
	if len(markers) != 1 || markers[0].ID != a.ID || markers[0].Lat != 51.5 || markers[0].Lon != -0.12 {
		t.Errorf("markers: %+v", markers)
	}
	ts.do(http.MethodPut, "/api/assets/"+a.ID, map[string]any{"visibility": "archive"}, nil)
	if ts.do(http.MethodGet, "/api/map/markers", nil, &markers); len(markers) != 0 {
		t.Errorf("markers without archived: %+v", markers)
	}
	if ts.do(http.MethodGet, "/api/map/markers?isArchived=true", nil, &markers); len(markers) != 1 {
		t.Errorf("markers with archived: %+v", markers)
	}

	var places []reverseGeocodeDTO
	ts.do(http.MethodGet, "/api/map/reverse-geocode?lat=51.5&lon=-0.12", nil, &places)
	if len(places) != 1 || places[0].City == nil || *places[0].City != "London" {
		t.Errorf("reverse geocode: %+v", places)
	}
	if ts.do(http.MethodGet, "/api/map/reverse-geocode?lat=0&lon=0", nil, &places); len(places) != 0 {
		t.Errorf("reverse geocode at sea: %+v", places)
	}
	if code := ts.do(http.MethodGet, "/api/map/reverse-geocode?lat=91&lon=0", nil, nil); code != http.StatusBadRequest {
		t.Errorf("invalid coordinates: %d", code)
	}

	var album albumDTO
	ts.do(http.MethodPost, "/api/albums", map[string]any{"albumName": "Trip", "assetIds": []string{a.ID, b.ID}}, &album)
	ts.do(http.MethodGet, "/api/albums/"+album.ID+"/map-markers", nil, &markers)
	if len(markers) != 1 || markers[0].ID != a.ID {
		t.Errorf("album markers: %+v", markers)
	}
}
