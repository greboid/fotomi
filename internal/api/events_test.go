package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"g5d.dev/fotomi/internal/vips"
)

type socketClient struct {
	t  *testing.T
	ws *websocket.Conn
}

func (ts *testServer) connectSocket() *socketClient {
	ts.t.Helper()
	url := "ws" + strings.TrimPrefix(ts.srv.URL, "http") + "/api/socket.io/?EIO=4&transport=websocket"
	header := http.Header{}
	if ts.token != "" {
		header.Set("x-immich-user-token", ts.token)
	}
	ws, _, err := websocket.Dial(context.Background(), url, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		ts.t.Fatal(err)
	}
	ts.t.Cleanup(func() { _ = ws.CloseNow() })
	c := &socketClient{t: ts.t, ws: ws}
	c.read() // Engine.IO open
	if err := ws.Write(context.Background(), websocket.MessageText, []byte("40")); err != nil {
		ts.t.Fatal(err)
	}
	if ack := c.read(); !strings.HasPrefix(ack, "40") {
		ts.t.Fatalf("expected a namespace ack, got %q", ack)
	}
	return c
}

func (c *socketClient) read() string {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, data, err := c.ws.Read(ctx)
	if err != nil {
		c.t.Fatalf("socket read: %v", err)
	}
	return string(data)
}

func (c *socketClient) event() (string, []json.RawMessage) {
	c.t.Helper()
	packet := c.read()
	data, ok := strings.CutPrefix(packet, "42")
	if !ok {
		c.t.Fatalf("expected an event, got %q", packet)
	}
	var parts []json.RawMessage
	if err := json.Unmarshal([]byte(data), &parts); err != nil {
		c.t.Fatal(err)
	}
	var name string
	_ = json.Unmarshal(parts[0], &name)
	return name, parts[1:]
}

func TestSocketEvents(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.loginAs("socket@example.com")
	c := ts.connectSocket()
	if name, args := c.event(); name != "on_server_version" || !strings.Contains(string(args[0]), `"major":3`) {
		t.Fatalf("expected server version, got %s %s", name, args)
	}

	var uploaded uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &uploaded)

	ts.do(http.MethodPut, "/api/assets/"+uploaded.ID, map[string]any{"isFavorite": true}, nil)
	if name, args := c.event(); name != "on_asset_update" || !strings.Contains(string(args[0]), uploaded.ID) {
		t.Fatalf("update: got %s %s", name, args)
	}
	ts.do(http.MethodDelete, "/api/assets", map[string]any{"ids": []string{uploaded.ID}}, nil)
	if name, args := c.event(); name != "on_asset_trash" || string(args[0]) != `["`+uploaded.ID+`"]` {
		t.Fatalf("trash: got %s %s", name, args)
	}
	ts.do(http.MethodPost, "/api/trash/restore", nil, nil)
	if name, _ := c.event(); name != "on_asset_restore" {
		t.Fatalf("restore: got %s", name)
	}
	ts.do(http.MethodDelete, "/api/assets", map[string]any{"ids": []string{uploaded.ID}, "force": true}, nil)
	if name, args := c.event(); name != "on_asset_delete" || string(args[0]) != `"`+uploaded.ID+`"` {
		t.Fatalf("delete: got %s %s", name, args)
	}

	ts.do(http.MethodPost, "/api/auth/logout", nil, nil)
	if got := c.read(); got != "41" {
		t.Fatalf("expected a disconnect on logout, got %q", got)
	}
}

func TestSocketUploadReady(t *testing.T) {
	if err := vips.Init(); err != nil {
		t.Skipf("libvips unavailable: %v", err)
	}
	ts := newTestServer(t, nil)
	ts.loginAs("ready@example.com")
	c := ts.connectSocket()
	c.event() // server version

	var uploaded uploadResponse
	ts.upload("a.jpg", testJPEG(t, 10), "2024-01-01T00:00:00.000Z", &uploaded)
	if _, err := ts.api.library.EnsureDerivatives(context.Background(), uploaded.ID); err != nil {
		t.Fatal(err)
	}
	if name, _ := c.event(); name != "on_upload_success" {
		t.Fatalf("expected on_upload_success, got %s", name)
	}
	name, args := c.event()
	if name != "AssetUploadReadyV2" {
		t.Fatalf("expected AssetUploadReadyV2, got %s", name)
	}
	var ready struct {
		Asset syncAssetV2     `json:"asset"`
		Exif  syncAssetExifV1 `json:"exif"`
	}
	if err := json.Unmarshal(args[0], &ready); err != nil {
		t.Fatal(err)
	}
	if ready.Asset.ID != uploaded.ID || ready.Asset.Thumbhash == nil || ready.Exif.AssetID != uploaded.ID {
		t.Fatalf("unexpected payload: %s", args[0])
	}
}

func TestSocketRejectsInvalidToken(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.token = "invalid"
	c := ts.connectSocket()
	if name, args := c.event(); name != "error" || string(args[0]) != `"unauthorized"` {
		t.Fatalf("got %s %s", name, args)
	}
	if got := c.read(); got != "41" {
		t.Fatalf("expected a disconnect, got %q", got)
	}
}
