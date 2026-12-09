package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"g5d.dev/fotomi/internal/store"
)

func (ts *testServer) rawJSON(method, path string, body any) (int, any, string) {
	ts.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, ts.srv.URL+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ts.token != "" {
		req.Header.Set("Authorization", "Bearer "+ts.token)
	}
	res, err := ts.client.Do(req)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer res.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(res.Body)
	var v any
	if buf.Len() > 0 && strings.Contains(res.Header.Get("Content-Type"), "json") &&
		!strings.Contains(res.Header.Get("Content-Type"), "jsonlines") {
		if err := json.Unmarshal(buf.Bytes(), &v); err != nil {
			ts.t.Fatalf("%s %s: invalid JSON: %v", method, path, err)
		}
	}
	return res.StatusCode, v, buf.String()
}

func TestImmichConformance(t *testing.T) {
	spec := loadImmichSpec(t)
	ts := newTestServer(t, func(c *Config) { c.ImmichVersion = "3.4.2" })

	check := func(method, specPath, path string, body any, wantStatus int) any {
		t.Helper()
		status, value, raw := ts.rawJSON(method, path, body)
		if status != wantStatus {
			t.Errorf("%s %s: status %d, want %d: %s", method, path, status, wantStatus, raw)
			return value
		}
		if schema := spec.responseSchema(t, method, specPath, status); schema != nil {
			for _, e := range spec.validate(schema, value, method+" "+specPath) {
				t.Error(e)
			}
		}
		return value
	}

	for _, p := range []string{"/server/ping", "/server/version", "/server/features", "/server/config",
		"/server/media-types", "/server/version-history", "/public/config"} {
		check(http.MethodGet, p, "/api"+p, nil, http.StatusOK)
	}

	verifier := oauth2.GenerateVerifier()
	authorize := check(http.MethodPost, "/oauth/authorize", "/api/oauth/authorize", map[string]string{
		"redirectUri": mobileRedirectURI, "state": "s", "codeChallenge": oauth2.S256ChallengeFromVerifier(verifier),
	}, http.StatusCreated).(map[string]any)
	code, _ := ts.provider.issue(authorize["url"].(string), map[string]any{"sub": "conformance", "email": "c@example.com"})
	login := check(http.MethodPost, "/oauth/callback", "/api/oauth/callback", map[string]string{
		"url": mobileRedirectURI + "?code=" + code + "&state=s", "state": "s", "codeVerifier": verifier,
	}, http.StatusCreated).(map[string]any)
	ts.token = login["accessToken"].(string)

	for _, p := range []string{"/server/about", "/server/storage", "/auth/status", "/users/me",
		"/users/me/preferences", "/users", "/assets/statistics", "/timeline/buckets", "/sync/ack"} {
		check(http.MethodGet, p, "/api"+p, nil, http.StatusOK)
	}
	check(http.MethodPost, "/auth/validateToken", "/api/auth/validateToken", nil, http.StatusOK)
	check(http.MethodGet, "/users/{id}", "/api/users/"+login["userId"].(string), nil, http.StatusOK)

	var uploaded uploadResponse
	ts.upload("photo.jpg", testJPEG(t, 50), "2024-05-03T12:00:00.000Z", &uploaded)
	id := uploaded.ID
	check(http.MethodPost, "/assets/bulk-upload-check", "/api/assets/bulk-upload-check", map[string]any{
		"assets": []map[string]string{{"id": "x", "checksum": strings.Repeat("0", 40)}},
	}, http.StatusOK)
	check(http.MethodGet, "/assets/{id}", "/api/assets/"+id, nil, http.StatusOK)
	check(http.MethodPut, "/assets/{id}", "/api/assets/"+id, map[string]any{"isFavorite": true}, http.StatusOK)
	check(http.MethodGet, "/timeline/bucket", "/api/timeline/bucket?timeBucket=2024-05-01", nil, http.StatusOK)

	types := []string{"AlbumsV1", "AuthUsersV2", "UsersV1", "AssetsV2", "AssetExifsV1", "AssetEditsV1", "AssetMetadataV1",
		"PartnersV1", "PartnerAssetsV2", "PartnerAssetExifsV1", "AlbumsV2", "AlbumUsersV1", "AlbumAssetsV2",
		"AlbumAssetExifsV1", "AlbumToAssetsV1", "MemoriesV2", "MemoryToAssetsV2", "StacksV1", "PartnerStacksV1",
		"UserMetadataV1", "PeopleV1", "AssetFacesV3", "AssetOcrV1"}
	for _, ty := range types {
		if !enumContains(spec, "SyncRequestType", ty) {
			t.Errorf("sync request type %s is not in the spec", ty)
		}
	}
	var kept uploadResponse
	ts.upload("kept.jpg", testJPEG(t, 60), "2024-05-04T12:00:00.000Z", &kept)

	person, _ := seedPerson(t, ts.store, login["userId"].(string), kept.ID)
	if err := ts.store.SetOCR(t.Context(), kept.ID, login["userId"].(string), "test", []*store.OCRText{{
		X: [4]float64{0.1, 0.5, 0.5, 0.1}, Y: [4]float64{0.1, 0.1, 0.2, 0.2}, BoxScore: 0.9, TextScore: 0.95, Text: "hello",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ts.store.SetDuplicateGroup(t.Context(), login["userId"].(string), []string{kept.ID, id}); err != nil {
		t.Fatal(err)
	}
	check(http.MethodGet, "/people", "/api/people", nil, http.StatusOK)
	check(http.MethodGet, "/people/{id}", "/api/people/"+person.ID, nil, http.StatusOK)
	check(http.MethodPut, "/people/{id}", "/api/people/"+person.ID, map[string]any{"name": "Someone", "isFavorite": true}, http.StatusOK)
	check(http.MethodPut, "/people", "/api/people", map[string]any{"people": []map[string]any{{"id": person.ID, "isHidden": false}}}, http.StatusOK)
	check(http.MethodGet, "/people/{id}/statistics", "/api/people/"+person.ID+"/statistics", nil, http.StatusOK)
	check(http.MethodGet, "/search/person", "/api/search/person?name=some", nil, http.StatusOK)
	check(http.MethodGet, "/faces", "/api/faces?id="+kept.ID, nil, http.StatusOK)
	check(http.MethodGet, "/assets/{id}/ocr", "/api/assets/"+kept.ID+"/ocr", nil, http.StatusOK)
	check(http.MethodGet, "/assets/{id}", "/api/assets/"+kept.ID, nil, http.StatusOK)
	check(http.MethodGet, "/duplicates", "/api/duplicates", nil, http.StatusOK)
	check(http.MethodPost, "/faces", "/api/faces", map[string]any{"assetId": id, "personId": person.ID, "imageWidth": 40,
		"imageHeight": 20, "x": 1, "y": 2, "width": 10, "height": 10}, http.StatusCreated)
	check(http.MethodPut, "/assets/{id}", "/api/assets/"+kept.ID, map[string]any{"latitude": 51.5, "longitude": -0.12}, http.StatusOK)
	check(http.MethodGet, "/map/markers", "/api/map/markers", nil, http.StatusOK)
	check(http.MethodGet, "/map/reverse-geocode", "/api/map/reverse-geocode?lat=51.5&lon=-0.12", nil, http.StatusOK)
	album := check(http.MethodPost, "/albums", "/api/albums", map[string]any{"albumName": "Trip", "assetIds": []string{kept.ID, id}},
		http.StatusCreated).(map[string]any)
	albumID := album["id"].(string)
	check(http.MethodGet, "/albums", "/api/albums", nil, http.StatusOK)
	check(http.MethodGet, "/albums/statistics", "/api/albums/statistics", nil, http.StatusOK)
	check(http.MethodGet, "/albums/{id}", "/api/albums/"+albumID, nil, http.StatusOK)
	check(http.MethodPatch, "/albums/{id}", "/api/albums/"+albumID, map[string]any{"albumName": "Holiday", "order": "asc"}, http.StatusOK)
	check(http.MethodPut, "/albums/{id}/assets", "/api/albums/"+albumID+"/assets", map[string]any{"ids": []string{kept.ID}}, http.StatusOK)
	check(http.MethodPut, "/albums/assets", "/api/albums/assets", map[string]any{"albumIds": []string{albumID}, "assetIds": []string{kept.ID}}, http.StatusOK)
	check(http.MethodGet, "/albums/{id}/map-markers", "/api/albums/"+albumID+"/map-markers", nil, http.StatusOK)
	check(http.MethodGet, "/timeline/buckets", "/api/timeline/buckets?albumId="+albumID, nil, http.StatusOK)
	albumLink := check(http.MethodPost, "/shared-links", "/api/shared-links", map[string]any{"type": "ALBUM", "albumId": albumID,
		"expiresAt": "2099-01-01T00:00:00.000Z", "password": "pw"}, http.StatusCreated).(map[string]any)
	assetLink := check(http.MethodPost, "/shared-links", "/api/shared-links", map[string]any{"type": "INDIVIDUAL",
		"assetIds": []string{kept.ID}}, http.StatusCreated).(map[string]any)
	check(http.MethodGet, "/shared-links", "/api/shared-links", nil, http.StatusOK)
	check(http.MethodGet, "/shared-links/{id}", "/api/shared-links/"+albumLink["id"].(string), nil, http.StatusOK)
	check(http.MethodPatch, "/shared-links/{id}", "/api/shared-links/"+assetLink["id"].(string),
		map[string]any{"description": "Hello", "slug": "hello"}, http.StatusOK)
	check(http.MethodPut, "/shared-links/{id}/assets", "/api/shared-links/"+assetLink["id"].(string)+"/assets",
		map[string]any{"assetIds": []string{id, kept.ID}}, http.StatusOK)
	check(http.MethodDelete, "/shared-links/{id}/assets", "/api/shared-links/"+assetLink["id"].(string)+"/assets",
		map[string]any{"assetIds": []string{id}}, http.StatusOK)
	check(http.MethodDelete, "/shared-links/{id}", "/api/shared-links/"+assetLink["id"].(string), nil, http.StatusNoContent)
	empty := check(http.MethodPost, "/albums", "/api/albums", map[string]any{"albumName": "Empty"}, http.StatusCreated).(map[string]any)
	check(http.MethodDelete, "/albums/{id}", "/api/albums/"+empty["id"].(string), nil, http.StatusNoContent)
	check(http.MethodPost, "/search/metadata", "/api/search/metadata", map[string]any{"filter": map[string]any{"ocr": map[string]string{"matches": "hello"}}}, http.StatusOK)
	check(http.MethodPost, "/search/smart", "/api/search/smart", map[string]any{"personIds": []string{person.ID}}, http.StatusOK)
	check(http.MethodDelete, "/assets", "/api/assets", map[string]any{"ids": []string{id}, "force": true}, http.StatusNoContent)
	check(http.MethodDelete, "/assets", "/api/assets", map[string]any{"ids": []string{kept.ID}}, http.StatusNoContent)
	status, _, raw := ts.rawJSON(http.MethodPost, "/api/sync/stream", map[string]any{"types": types})
	if status != http.StatusOK {
		t.Fatalf("sync stream: status %d: %s", status, raw)
	}
	seen := map[string]bool{}
	scanner := bufio.NewScanner(strings.NewReader(raw))
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		var line struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
			Ack  string         `json:"ack"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("invalid sync line %q: %v", scanner.Text(), err)
		}
		seen[line.Type] = true
		if !enumContains(spec, "SyncEntityType", line.Type) {
			t.Errorf("sync entity type %s is not in the spec", line.Type)
		}
		if !strings.HasPrefix(line.Ack, line.Type+"|") {
			t.Errorf("sync %s: ack %q does not start with its type", line.Type, line.Ack)
		}
		schemaName := syncSchemaName(line.Type)
		if spec.Components.Schemas[schemaName] == nil {
			t.Errorf("no schema %s for sync type %s", schemaName, line.Type)
			continue
		}
		for _, e := range spec.validate(&openAPISchema{Ref: "#/components/schemas/" + schemaName}, line.Data, "sync "+line.Type) {
			t.Error(e)
		}
	}
	for _, want := range []string{"AuthUserV2", "UserV1", "AssetV2", "AssetExifV1", "AssetDeleteV1", "PersonV1",
		"AssetFaceV3", "AssetOcrV1", "AlbumV2", "AlbumDeleteV1", "AlbumUserV1", "AlbumToAssetV1", "AlbumToAssetDeleteV1",
		"SyncCompleteV1"} {
		if !seen[want] {
			t.Errorf("sync stream did not include %s", want)
		}
	}

	check(http.MethodPost, "/trash/empty", "/api/trash/empty", nil, http.StatusOK)
	check(http.MethodPost, "/trash/restore", "/api/trash/restore", nil, http.StatusOK)
	check(http.MethodPost, "/auth/logout", "/api/auth/logout", nil, http.StatusOK)
}

func syncSchemaName(entityType string) string {
	switch entityType {
	case "SyncCompleteV1", "SyncAckV1", "SyncResetV1":
		return entityType
	}
	return "Sync" + entityType
}

func enumContains(spec *openAPISpec, schema, value string) bool {
	s := spec.Components.Schemas[schema]
	if s == nil {
		return false
	}
	for _, v := range s.Enum {
		if v == value {
			return true
		}
	}
	return false
}
