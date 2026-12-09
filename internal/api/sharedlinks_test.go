package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"g5d.dev/fotomi/internal/vips"
)

// anon makes requests without the logged-in user's token, keeping cookies between them.
type anon struct {
	t      *testing.T
	base   string
	client *http.Client
}

func (ts *testServer) anonymous() *anon {
	jar, _ := cookiejar.New(nil)
	return &anon{t: ts.t, base: ts.srv.URL, client: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (a *anon) request(method, path string, body any) (*http.Response, []byte) {
	a.t.Helper()
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, a.base+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.client.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res, data
}

func (a *anon) info(key string) (int, shareInfoDTO) {
	a.t.Helper()
	res, data := a.request(http.MethodGet, "/share/"+key+"/info", nil)
	var info shareInfoDTO
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(data, &info); err != nil {
			a.t.Fatal(err)
		}
	}
	return res.StatusCode, info
}

func TestSharedLinksAPI(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("a@example.com")
	var a, b, c uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-02-01T00:00:00.000Z", &b)
	ts.upload("c.jpg", testJPEG(t, 30), "2024-03-01T00:00:00.000Z", &c)

	var link sharedLinkDTO
	if code := ts.do(http.MethodPost, "/api/shared-links", map[string]any{"type": "INDIVIDUAL", "assetIds": []string{a.ID, a.ID}}, &link); code != http.StatusCreated {
		t.Fatalf("create individual link: %d", code)
	}
	if link.Key == "" || link.Type != "INDIVIDUAL" || len(link.Assets) != 1 || link.Assets[0].ID != a.ID ||
		!link.AllowDownload || !link.ShowMetadata || link.Password != nil || link.ExpiresAt != nil {
		t.Fatalf("created link: %+v", link)
	}

	for name, body := range map[string]map[string]any{
		"unknown asset": {"type": "INDIVIDUAL", "assetIds": []string{"00000000-0000-4000-8000-000000000000"}},
		"no assets":     {"type": "INDIVIDUAL"},
		"no album":      {"type": "ALBUM"},
		"unknown album": {"type": "ALBUM", "albumId": "00000000-0000-4000-8000-000000000000"},
		"upload":        {"type": "INDIVIDUAL", "assetIds": []string{a.ID}, "allowUpload": true},
		"bad slug":      {"type": "INDIVIDUAL", "assetIds": []string{a.ID}, "slug": "a/b"},
		"bad type":      {"type": "OTHER"},
	} {
		if code := ts.do(http.MethodPost, "/api/shared-links", body, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}

	var album albumDTO
	ts.do(http.MethodPost, "/api/albums", map[string]any{"albumName": "Trip", "assetIds": []string{b.ID}}, &album)
	var albumLink sharedLinkDTO
	if code := ts.do(http.MethodPost, "/api/shared-links", map[string]any{"type": "ALBUM", "albumId": album.ID,
		"slug": "trip", "showMetadata": false, "allowDownload": false}, &albumLink); code != http.StatusCreated {
		t.Fatalf("create album link: %d", code)
	}
	if albumLink.Album == nil || albumLink.Album.ID != album.ID || len(albumLink.Assets) != 0 || albumLink.AllowDownload ||
		albumLink.ShowMetadata || albumLink.Slug == nil || *albumLink.Slug != "trip" {
		t.Fatalf("album link: %+v", albumLink)
	}
	ts.do(http.MethodGet, "/api/albums/"+album.ID, nil, &album)
	if !album.HasSharedLink {
		t.Error("album should have a shared link")
	}
	if code := ts.do(http.MethodPost, "/api/shared-links", map[string]any{"type": "INDIVIDUAL", "assetIds": []string{a.ID},
		"slug": "trip"}, nil); code != http.StatusBadRequest {
		t.Errorf("duplicate slug: %d", code)
	}

	var links []sharedLinkDTO
	ts.do(http.MethodGet, "/api/shared-links", nil, &links)
	if len(links) != 2 {
		t.Errorf("links: %d", len(links))
	}
	ts.do(http.MethodGet, "/api/shared-links?albumId="+album.ID, nil, &links)
	if len(links) != 1 || links[0].ID != albumLink.ID {
		t.Errorf("album links: %+v", links)
	}

	expiry := "2099-01-01T00:00:00.000Z"
	var updated sharedLinkDTO
	if code := ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"description": "Hi", "password": "pw",
		"expiresAt": expiry, "allowDownload": false}, &updated); code != http.StatusOK {
		t.Fatalf("update: %d", code)
	}
	if updated.Description == nil || *updated.Description != "Hi" || updated.Password == nil || *updated.Password != "pw" ||
		updated.ExpiresAt == nil || *updated.ExpiresAt != expiry || updated.AllowDownload || !updated.ShowMetadata {
		t.Fatalf("updated link: %+v", updated)
	}
	ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"showMetadata": false}, &updated)
	if updated.Description == nil || updated.Password == nil || updated.ExpiresAt == nil || updated.ShowMetadata {
		t.Errorf("partial update changed other fields: %+v", updated)
	}
	ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"password": nil, "expiresAt": nil}, &updated)
	if updated.Password != nil || updated.ExpiresAt != nil || updated.Description == nil {
		t.Errorf("clearing fields: %+v", updated)
	}

	var results []assetIDResult
	ts.do(http.MethodPut, "/api/shared-links/"+link.ID+"/assets", map[string]any{"assetIds": []string{a.ID, c.ID,
		"00000000-0000-4000-8000-000000000000"}}, &results)
	if len(results) != 3 || results[0].Error != "duplicate" || !results[1].Success || results[2].Error != "no_permission" {
		t.Errorf("add assets: %+v", results)
	}
	ts.do(http.MethodDelete, "/api/shared-links/"+link.ID+"/assets", map[string]any{"assetIds": []string{c.ID, b.ID}}, &results)
	if len(results) != 2 || !results[0].Success || results[1].Error != "not_found" {
		t.Errorf("remove assets: %+v", results)
	}
	if code := ts.do(http.MethodPut, "/api/shared-links/"+albumLink.ID+"/assets", map[string]any{"assetIds": []string{a.ID}}, nil); code != http.StatusBadRequest {
		t.Errorf("adding assets to an album link: %d", code)
	}

	ts.loginAs("b@example.com")
	if code := ts.do(http.MethodGet, "/api/shared-links/"+link.ID, nil, nil); code != http.StatusBadRequest {
		t.Errorf("another user's link: %d", code)
	}
	if code := ts.do(http.MethodDelete, "/api/shared-links/"+link.ID, nil, nil); code != http.StatusBadRequest {
		t.Errorf("deleting another user's link: %d", code)
	}
}

func TestSharePublic(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("a@example.com")
	var a, b, c uploadResponse
	original := testJPEG(t, 10)
	ts.upload("a.jpg", original, "2024-01-01T00:00:00.000Z", &a)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-02-01T00:00:00.000Z", &b)
	ts.upload("c.jpg", testJPEG(t, 30), "2024-03-01T00:00:00.000Z", &c)
	var link sharedLinkDTO
	ts.do(http.MethodPost, "/api/shared-links", map[string]any{"type": "INDIVIDUAL", "assetIds": []string{a.ID, b.ID},
		"description": "Two photos"}, &link)
	anon := ts.anonymous()

	code, info := anon.info(link.Key)
	if code != http.StatusOK || info.Type != "INDIVIDUAL" || info.Description != "Two photos" || len(info.Assets) != 2 ||
		info.Assets[0].ID != a.ID || info.Assets[0].Metadata == nil || info.Assets[0].Metadata.FileName != "a.jpg" ||
		!info.Assets[0].Download {
		t.Fatalf("info: %d %+v", code, info)
	}
	if code, _ := anon.info("wrong"); code != http.StatusNotFound {
		t.Errorf("unknown key: %d", code)
	}

	res, data := anon.request(http.MethodGet, "/share/"+link.Key+"/assets/"+a.ID+"/download", nil)
	if res.StatusCode != http.StatusOK || !bytes.Equal(data, original) ||
		!strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") ||
		res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("download: %d %v", res.StatusCode, res.Header)
	}
	for _, path := range []string{"/assets/" + c.ID + "/download", "/assets/" + c.ID + "/thumbnail", "/assets/" + c.ID + "/video"} {
		if res, _ := anon.request(http.MethodGet, "/share/"+link.Key+path, nil); res.StatusCode != http.StatusNotFound {
			t.Errorf("unshared asset %s: %d", path, res.StatusCode)
		}
	}
	if res, _ := anon.request(http.MethodGet, "/share/"+link.Key+"/assets/"+a.ID+"/video", nil); res.StatusCode != http.StatusBadRequest {
		t.Errorf("video of an image: %d", res.StatusCode)
	}
	if res, _ := anon.request(http.MethodGet, "/api/assets/"+a.ID+"/original", nil); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("API without a session: %d", res.StatusCode)
	}

	ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"allowDownload": false, "showMetadata": false}, nil)
	_, info = anon.info(link.Key)
	if info.Assets[0].Metadata != nil || info.Assets[0].Download || info.AllowDownload {
		t.Errorf("info without metadata or downloads: %+v", info)
	}
	if res, _ := anon.request(http.MethodGet, "/share/"+link.Key+"/assets/"+a.ID+"/download", nil); res.StatusCode != http.StatusForbidden {
		t.Errorf("download when disabled: %d", res.StatusCode)
	}
	if vips.Init() == nil {
		ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"allowDownload": true}, nil)
		res, data := anon.request(http.MethodGet, "/share/"+link.Key+"/assets/"+a.ID+"/download", nil)
		if res.StatusCode != http.StatusOK || bytes.Equal(data, original) || res.Header.Get("Content-Type") != "image/jpeg" ||
			strings.Contains(res.Header.Get("Content-Disposition"), "a.jpg") {
			t.Errorf("download without metadata: %d %v", res.StatusCode, res.Header)
		}
		ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"allowDownload": false}, nil)
	}

	ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"password": "secret"}, nil)
	if code, _ := anon.info(link.Key); code != http.StatusUnauthorized {
		t.Errorf("info without password: %d", code)
	}
	if res, _ := anon.request(http.MethodGet, "/share/"+link.Key+"/assets/"+a.ID+"/thumbnail", nil); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("thumbnail without password: %d", res.StatusCode)
	}
	if res, _ := anon.request(http.MethodPost, "/share/"+link.Key+"/login", map[string]string{"password": "wrong"}); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password: %d", res.StatusCode)
	}
	if res, _ := anon.request(http.MethodPost, "/share/"+link.Key+"/login", map[string]string{"password": "secret"}); res.StatusCode != http.StatusNoContent {
		t.Errorf("password: %d", res.StatusCode)
	}
	if code, _ := anon.info(link.Key); code != http.StatusOK {
		t.Errorf("info after password: %d", code)
	}
	ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"password": "changed"}, nil)
	if code, _ := anon.info(link.Key); code != http.StatusUnauthorized {
		t.Errorf("info after the password changed: %d", code)
	}

	ts.do(http.MethodDelete, "/api/assets", map[string]any{"ids": []string{b.ID}}, nil)
	ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"password": nil}, nil)
	if _, info := anon.info(link.Key); len(info.Assets) != 1 {
		t.Errorf("trashed asset still shared: %+v", info.Assets)
	}

	past := time.Now().Add(-time.Minute).UTC().Format(jsonTime)
	ts.do(http.MethodPatch, "/api/shared-links/"+link.ID, map[string]any{"expiresAt": past}, nil)
	if code, _ := anon.info(link.Key); code != http.StatusNotFound {
		t.Errorf("expired link: %d", code)
	}

	var album albumDTO
	ts.do(http.MethodPost, "/api/albums", map[string]any{"albumName": "Trip", "assetIds": []string{a.ID}}, &album)
	var albumLink sharedLinkDTO
	ts.do(http.MethodPost, "/api/shared-links", map[string]any{"type": "ALBUM", "albumId": album.ID, "slug": "trip"}, &albumLink)
	ts.do(http.MethodPut, "/api/albums/"+album.ID+"/assets", map[string]any{"ids": []string{c.ID}}, nil)
	if _, info := anon.info(albumLink.Key); info.Title != "Trip" || len(info.Assets) != 2 || info.Assets[0].ID != c.ID {
		t.Errorf("album link: %+v", info)
	}
	if res, _ := anon.request(http.MethodGet, "/s/trip", nil); res.StatusCode != http.StatusFound ||
		res.Header.Get("Location") != "/share/"+albumLink.Key {
		t.Errorf("slug: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ := anon.request(http.MethodGet, "/s/nope", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown slug: %d", res.StatusCode)
	}

	ts.do(http.MethodDelete, "/api/albums/"+album.ID, nil, nil)
	if code, _ := anon.info(albumLink.Key); code != http.StatusNotFound {
		t.Errorf("link to a deleted album: %d", code)
	}
}

func TestShareExternalDomain(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.ShareURL = "https://p.example.com/" })
	var config map[string]any
	ts.do(http.MethodGet, "/api/server/config", nil, &config)
	if config["externalDomain"] != "https://p.example.com" {
		t.Errorf("externalDomain: %v", config["externalDomain"])
	}
}
