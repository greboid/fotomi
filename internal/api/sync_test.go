package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type syncLine struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
	Ack  string         `json:"ack"`
}

func (ts *testServer) stream(body map[string]any) []syncLine {
	ts.t.Helper()
	status, _, raw := ts.rawJSON(http.MethodPost, "/api/sync/stream", body)
	if status != http.StatusOK {
		ts.t.Fatalf("sync stream: status %d: %s", status, raw)
	}
	var lines []syncLine
	scanner := bufio.NewScanner(strings.NewReader(raw))
	for scanner.Scan() {
		var l syncLine
		if err := json.Unmarshal(scanner.Bytes(), &l); err != nil {
			ts.t.Fatalf("invalid sync line %q: %v", scanner.Text(), err)
		}
		lines = append(lines, l)
	}
	return lines
}

func (ts *testServer) ackAll(lines []syncLine) {
	ts.t.Helper()
	acks := make([]string, len(lines))
	for i, l := range lines {
		acks[i] = l.Ack
	}
	if status := ts.do(http.MethodPost, "/api/sync/ack", map[string]any{"acks": acks}, nil); status != http.StatusNoContent {
		ts.t.Fatalf("ack: status %d", status)
	}
}

func lineTypes(lines []syncLine) []string {
	types := make([]string, len(lines))
	for i, l := range lines {
		types[i] = l.Type
	}
	return types
}

var mobileSyncTypes = map[string]any{"types": []string{"AuthUsersV2", "UsersV1", "AssetsV2", "AssetExifsV1",
	"AlbumsV2", "PeopleV1"}}

func TestSyncStream(t *testing.T) {
	ts := newTestServer(t, nil)
	user := ts.loginAs("sync@example.com")

	var first, second uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &first)
	ts.upload("b.jpg", testJPEG(t, 20), "2024-01-02T00:00:00.000Z", &second)

	lines := ts.stream(mobileSyncTypes)
	want := []string{"AuthUserV2", "UserV1", "AssetV2", "AssetV2", "AssetExifV1", "AssetExifV1", "SyncCompleteV1"}
	if got := lineTypes(lines); !slices.Equal(got, want) {
		t.Fatalf("initial stream: got %v, want %v", got, want)
	}
	if lines[0].Data["id"] != user.ID || lines[2].Data["id"] != first.ID || lines[3].Data["id"] != second.ID {
		t.Fatalf("unexpected entities: %+v", lines)
	}
	if lines[2].Data["duration"] != nil {
		t.Errorf("image duration = %v, want null", lines[2].Data["duration"])
	}
	ts.ackAll(lines)

	if got := lineTypes(ts.stream(mobileSyncTypes)); !slices.Equal(got, []string{"SyncCompleteV1"}) {
		t.Fatalf("stream after ack: %v", got)
	}

	// Changes and deletions are sent once each, with deletions first.
	ts.do(http.MethodPut, "/api/assets/"+first.ID, map[string]any{"isFavorite": true}, nil)
	ts.do(http.MethodDelete, "/api/assets", map[string]any{"ids": []string{second.ID}, "force": true}, nil)
	lines = ts.stream(mobileSyncTypes)
	want = []string{"AssetDeleteV1", "AssetV2", "AssetExifV1", "SyncCompleteV1"}
	if got := lineTypes(lines); !slices.Equal(got, want) {
		t.Fatalf("stream after changes: got %v, want %v", got, want)
	}
	if lines[0].Data["assetId"] != second.ID || lines[1].Data["isFavorite"] != true {
		t.Fatalf("unexpected changes: %+v", lines)
	}
	ts.ackAll(lines)

	var acks []syncAckDTO
	ts.do(http.MethodGet, "/api/sync/ack", nil, &acks)
	if len(acks) != 6 {
		t.Fatalf("expected an ack per entity type, got %+v", acks)
	}

	// Deleting an ack resends that type from the start.
	ts.do(http.MethodDelete, "/api/sync/ack", map[string]any{"types": []string{"AssetExifV1"}}, nil)
	if got := lineTypes(ts.stream(mobileSyncTypes)); !slices.Equal(got, []string{"AssetExifV1", "SyncCompleteV1"}) {
		t.Fatalf("stream after deleting exif ack: %v", got)
	}

	// A reset request ignores all acks.
	want = []string{"AssetDeleteV1", "AssetV2", "SyncCompleteV1"}
	if got := lineTypes(ts.stream(map[string]any{"types": []string{"AssetsV2"}, "reset": true})); !slices.Equal(got, want) {
		t.Fatalf("reset stream: got %v, want %v", got, want)
	}
}

func TestSyncStreamIsPerUser(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("one@example.com")
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", nil)
	ts.loginAs("two@example.com")

	got := lineTypes(ts.stream(mobileSyncTypes))
	want := []string{"AuthUserV2", "UserV1", "UserV1", "SyncCompleteV1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSyncResetAck(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("reset@example.com")
	ts.ackAll(ts.stream(mobileSyncTypes))

	if status := ts.do(http.MethodPost, "/api/sync/ack", map[string]any{"acks": []string{"SyncResetV1|reset"}}, nil); status != http.StatusNoContent {
		t.Fatalf("reset ack: status %d", status)
	}
	var acks []syncAckDTO
	ts.do(http.MethodGet, "/api/sync/ack", nil, &acks)
	if len(acks) != 0 {
		t.Fatalf("expected acks to be cleared, got %+v", acks)
	}
}

func TestSyncRejectsInvalidTypes(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("invalid@example.com")
	if status := ts.do(http.MethodPost, "/api/sync/stream", map[string]any{"types": []string{"Bogus"}}, nil); status != http.StatusBadRequest {
		t.Errorf("stream: status %d", status)
	}
	if status := ts.do(http.MethodPost, "/api/sync/ack", map[string]any{"acks": []string{"Bogus|x"}}, nil); status != http.StatusBadRequest {
		t.Errorf("ack: status %d", status)
	}
}

func TestLivePhotoUpload(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("live@example.com")

	var photo uploadResponse
	if status := ts.uploadWith("p.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z",
		map[string]string{"livePhotoVideoId": "6f1b0c1e-1c2d-4e5f-8a9b-0c1d2e3f4a5b"}, &photo); status != http.StatusBadRequest {
		t.Fatalf("unknown live photo video: status %d", status)
	}
	if status := ts.uploadWith("p.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z",
		map[string]string{"duration": "1500"}, &photo); status != http.StatusCreated {
		t.Fatalf("upload: status %d", status)
	}
	var asset assetDTO
	ts.do(http.MethodGet, "/api/assets/"+photo.ID, nil, &asset)
	if asset.Duration != nil || asset.LivePhotoVideoID != nil {
		t.Fatalf("image should have no duration or video: %+v", asset)
	}
}

func TestParseUploadDuration(t *testing.T) {
	for in, want := range map[string]int64{"1500": 1500, "0:00:01.500000": 1500, "1:02:03.000": 3723000} {
		if got := parseUploadDuration(in); got == nil || *got != want {
			t.Errorf("parseUploadDuration(%q) = %v, want %d", in, got, want)
		}
	}
	for _, in := range []string{"", "abc"} {
		if got := parseUploadDuration(in); got != nil {
			t.Errorf("parseUploadDuration(%q) = %d, want nil", in, *got)
		}
	}
}
