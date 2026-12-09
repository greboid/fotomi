package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"g5d.dev/fotomi/internal/library"
	"g5d.dev/fotomi/internal/store"
)

type testServer struct {
	t        *testing.T
	srv      *httptest.Server
	api      *Server
	store    *store.Store
	provider *fakeProvider
	client   *http.Client
	token    string
}

func newTestServer(t *testing.T, configure func(*Config)) *testServer {
	t.Helper()
	provider := newFakeProvider(t)
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	lib, err := library.New(db, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		ImmichVersion: "3.4.2",
		DataDir:       dir,
		OIDC:          OIDCConfig{Issuer: provider.srv.URL, ClientID: "fotomi", Scopes: []string{"openid", "email"}},
	}
	if configure != nil {
		configure(&config)
	}
	s, err := New(db, lib, nil, config)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.Register(mux)
	s.RegisterShare(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &testServer{t: t, srv: srv, api: s, store: db, provider: provider, client: &http.Client{}}
}

func (ts *testServer) do(method, path string, body any, out any) int {
	ts.t.Helper()
	var reader *bytes.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
		reader = bytes.NewReader(nil)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			ts.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
		contentType = "application/json"
	}
	req, err := http.NewRequest(method, ts.srv.URL+path, reader)
	if err != nil {
		ts.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return ts.send(req, out)
}

func (ts *testServer) send(req *http.Request, out any) int {
	ts.t.Helper()
	if ts.token != "" {
		req.Header.Set("Authorization", "Bearer "+ts.token)
	}
	res, err := ts.client.Do(req)
	if err != nil {
		ts.t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			ts.t.Fatalf("decoding %s %s: %v", req.Method, req.URL.Path, err)
		}
	}
	return res.StatusCode
}

func (ts *testServer) upload(filename string, data []byte, createdAt string, out any) int {
	ts.t.Helper()
	return ts.uploadWith(filename, data, createdAt, nil, out)
}

func (ts *testServer) uploadWith(filename string, data []byte, createdAt string, extra map[string]string, out any) int {
	ts.t.Helper()
	return ts.uploadFiles(map[string][]byte{"assetData": data}, filename, createdAt, extra, out)
}

// uploadFiles sends each file as a part named by its key, before the metadata fields.
func (ts *testServer) uploadFiles(files map[string][]byte, filename, createdAt string, extra map[string]string, out any) int {
	ts.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	// The file deliberately precedes the metadata fields, which must still be honoured.
	for field, data := range files {
		name := filename
		if field != "assetData" {
			name += ".xmp"
		}
		fw, _ := mw.CreateFormFile(field, name)
		_, _ = fw.Write(data)
	}
	for k, v := range map[string]string{
		"deviceAssetId":  filename,
		"deviceId":       "test",
		"fileCreatedAt":  createdAt,
		"fileModifiedAt": createdAt,
	} {
		_ = mw.WriteField(k, v)
	}
	for k, v := range extra {
		_ = mw.WriteField(k, v)
	}
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.srv.URL+"/api/assets", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return ts.send(req, out)
}

// loginAs bypasses OIDC.
func (ts *testServer) loginAs(email string) *store.User {
	ts.t.Helper()
	user, err := ts.store.CreateUser(context.Background(), email, "Test", "sub-"+email, true)
	if err != nil {
		ts.t.Fatal(err)
	}
	ts.token = rand.Text()
	if _, err := ts.store.CreateSession(context.Background(), ts.token, user.ID, "", ""); err != nil {
		ts.t.Fatal(err)
	}
	return user
}

func testJPEG(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	img.Set(0, 0, color.RGBA{A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAuthentication(t *testing.T) {
	ts := newTestServer(t, nil)

	var config map[string]any
	ts.do(http.MethodGet, "/api/server/config", nil, &config)
	if config["isInitialized"] != true {
		t.Fatalf("expected initialised server, got %v", config["isInitialized"])
	}
	var features map[string]any
	ts.do(http.MethodGet, "/api/server/features", nil, &features)
	if features["oauth"] != true || features["passwordLogin"] != false {
		t.Fatalf("unexpected features: %v", features)
	}

	if code := ts.do(http.MethodPost, "/api/auth/login",
		map[string]string{"email": "admin@example.com", "password": "x"}, nil); code != http.StatusUnauthorized {
		t.Fatalf("password login: got %d", code)
	}
	if code := ts.do(http.MethodGet, "/api/users/me", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /users/me: got %d", code)
	}

	ts.loginAs("admin@example.com")
	var me userAdminDTO
	if code := ts.do(http.MethodGet, "/api/users/me", nil, &me); code != http.StatusOK || me.Email != "admin@example.com" {
		t.Fatalf("/users/me: got %d %+v", code, me)
	}
	if code := ts.do(http.MethodPost, "/api/auth/logout", nil, nil); code != http.StatusOK {
		t.Fatalf("logout: got %d", code)
	}
	if code := ts.do(http.MethodGet, "/api/users/me", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("after logout: got %d", code)
	}
}

func TestUploadAndTimeline(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("admin@example.com")

	first := testJPEG(t, 10)
	var res uploadResponse
	if code := ts.upload("first.jpg", first, "2024-05-03T12:00:00.000Z", &res); code != http.StatusCreated || res.Status != "created" {
		t.Fatalf("upload: got %d %+v", code, res)
	}
	firstID := res.ID

	if code := ts.upload("again.jpg", first, "2024-05-03T12:00:00.000Z", &res); code != http.StatusOK || res.Status != "duplicate" || res.ID != firstID {
		t.Fatalf("duplicate upload: got %d %+v", code, res)
	}
	if code := ts.upload("second.jpg", testJPEG(t, 200), "2023-01-15T08:00:00+02:00", &res); code != http.StatusCreated {
		t.Fatalf("second upload: got %d", code)
	}
	if code := ts.upload("notes.txt", []byte("hello"), "2023-01-15T08:00:00Z", nil); code != http.StatusBadRequest {
		t.Fatalf("unsupported upload: got %d", code)
	}

	sum := sha1.Sum(first) //nolint:gosec
	var check struct {
		Results []bulkUploadCheckResult `json:"results"`
	}
	ts.do(http.MethodPost, "/api/assets/bulk-upload-check", map[string]any{"assets": []map[string]string{
		{"id": "a", "checksum": hex.EncodeToString(sum[:])},
		{"id": "b", "checksum": strings.Repeat("0", 40)},
	}}, &check)
	if len(check.Results) != 2 || check.Results[0].Action != "reject" || *check.Results[0].AssetID != firstID ||
		check.Results[1].Action != "accept" {
		t.Fatalf("bulk upload check: %+v", check.Results)
	}

	var buckets []timeBucketDTO
	ts.do(http.MethodGet, "/api/timeline/buckets", nil, &buckets)
	want := []timeBucketDTO{{"2024-05-01", 1}, {"2023-01-01", 1}}
	if len(buckets) != len(want) || buckets[0] != want[0] || buckets[1] != want[1] {
		t.Fatalf("buckets: got %+v, want %+v", buckets, want)
	}

	var bucket timeBucketAssetsDTO
	ts.do(http.MethodGet, "/api/timeline/bucket?timeBucket=2024-05-01", nil, &bucket)
	if len(bucket.ID) != 1 || bucket.ID[0] != firstID || !bucket.IsImage[0] || bucket.Ratio[0] != 2 {
		t.Fatalf("bucket: %+v", bucket)
	}

	if code := ts.do(http.MethodDelete, "/api/assets", map[string]any{"ids": []string{firstID}}, nil); code != http.StatusNoContent {
		t.Fatalf("trash: got %d", code)
	}
	ts.do(http.MethodGet, "/api/timeline/buckets", nil, &buckets)
	if len(buckets) != 1 {
		t.Fatalf("buckets after trash: %+v", buckets)
	}
	ts.do(http.MethodGet, "/api/timeline/buckets?isTrashed=true", nil, &buckets)
	if len(buckets) != 1 || buckets[0].TimeBucket != "2024-05-01" {
		t.Fatalf("trashed buckets: %+v", buckets)
	}
}
