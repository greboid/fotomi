package api

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestPlaybackServesEncodedVideo(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("a@example.com")

	var up uploadResponse
	if code := ts.upload("clip.mkv", []byte("original"), "2024-01-01T00:00:00.000Z", &up); code != http.StatusCreated {
		t.Fatalf("upload: %d", code)
	}

	get := func() (string, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.srv.URL+"/api/assets/"+up.ID+"/video/playback", nil)
		req.Header.Set("Authorization", "Bearer "+ts.token)
		res, err := ts.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.Header.Get("Content-Type"), string(body)
	}

	if ct, body := get(); ct != "video/x-matroska" || body != "original" {
		t.Fatalf("before transcode: %q %q", ct, body)
	}

	rel := "encoded-video/" + up.ID + ".mp4"
	path := ts.api.library.Path(rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("encoded"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := ts.store.SetEncodedVideo(t.Context(), up.ID, &rel, "test"); err != nil {
		t.Fatal(err)
	}
	if ct, body := get(); ct != "video/mp4" || body != "encoded" {
		t.Fatalf("after transcode: %q %q", ct, body)
	}

	// A missing transcode falls back to the original.
	_ = os.Remove(path)
	if ct, body := get(); ct != "video/x-matroska" || body != "original" {
		t.Fatalf("missing transcode: %q %q", ct, body)
	}
}
