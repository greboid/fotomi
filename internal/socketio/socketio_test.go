package socketio

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func newTestServer(t *testing.T, s *Server) string {
	t.Helper()
	if s.Authenticate == nil {
		s.Authenticate = func(r *http.Request) (Identity, bool) {
			user := r.Header.Get("X-User")
			return Identity{UserID: user, SessionID: "session-" + user}, user != ""
		}
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/?EIO=4&transport=websocket"
}

type client struct {
	t  *testing.T
	ws *websocket.Conn
}

func dial(t *testing.T, url, user string) *client {
	t.Helper()
	header := http.Header{}
	if user != "" {
		header.Set("X-User", user)
	}
	ws, _, err := websocket.Dial(context.Background(), url, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	c := &client{t: t, ws: ws}
	if open := c.read(); !strings.HasPrefix(open, `0{"maxPayload":`) {
		t.Fatalf("expected an open packet, got %q", open)
	}
	return c
}

func (c *client) read() string {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, data, err := c.ws.Read(ctx)
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	return string(data)
}

func (c *client) write(packet string) {
	c.t.Helper()
	if err := c.ws.Write(context.Background(), websocket.MessageText, []byte(packet)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) join() {
	c.t.Helper()
	c.write("40")
	if ack := c.read(); !strings.HasPrefix(ack, `40{"sid":`) {
		c.t.Fatalf("expected a connect ack, got %q", ack)
	}
}

func TestEmitToUser(t *testing.T) {
	connected := make(chan *Conn, 2)
	s := &Server{OnConnect: func(c *Conn) {
		c.Emit("welcome", map[string]int{"n": 1})
		connected <- c
	}}
	url := newTestServer(t, s)

	alice := dial(t, url, "alice")
	alice.join()
	if got := alice.read(); got != `42["welcome",{"n":1}]` {
		t.Fatalf("welcome: %q", got)
	}
	<-connected
	bob := dial(t, url, "bob")
	bob.join()
	bob.read()
	<-connected

	s.Emit("alice", "on_asset_trash", []string{"a", "b"})
	if got := alice.read(); got != `42["on_asset_trash",["a","b"]]` {
		t.Fatalf("alice: %q", got)
	}
	s.Emit("bob", "on_asset_delete", "c")
	if got := bob.read(); got != `42["on_asset_delete","c"]` {
		t.Fatalf("bob: %q", got)
	}
}

func TestUnauthenticatedIsDisconnected(t *testing.T) {
	c := dial(t, newTestServer(t, &Server{}), "")
	c.join()
	if got := c.read(); got != `42["error","unauthorized"]` {
		t.Fatalf("error event: %q", got)
	}
	if got := c.read(); got != "41" {
		t.Fatalf("disconnect: %q", got)
	}
}

func TestDisconnectSession(t *testing.T) {
	connected := make(chan *Conn, 1)
	s := &Server{OnConnect: func(c *Conn) { connected <- c }}
	c := dial(t, newTestServer(t, s), "carol")
	c.join()
	<-connected
	s.DisconnectSession("session-carol")
	if got := c.read(); got != "41" {
		t.Fatalf("disconnect: %q", got)
	}
	if len(s.matching(func(*Conn) bool { return true })) != 0 {
		t.Fatal("connection was not removed")
	}
}

func TestPing(t *testing.T) {
	c := dial(t, newTestServer(t, &Server{PingInterval: 50 * time.Millisecond}), "dave")
	c.join()
	for range 3 {
		if got := c.read(); got != "2" {
			t.Fatalf("expected ping, got %q", got)
		}
		c.write("3")
	}
	// Without a pong the server closes the connection.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		if _, _, err := c.ws.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("connection was not closed")
			}
			return
		}
	}
}

func TestInvalidNamespace(t *testing.T) {
	c := dial(t, newTestServer(t, &Server{}), "erin")
	c.write("40/admin,")
	if got := c.read(); got != `44/admin,{"message":"Invalid namespace"}` {
		t.Fatalf("got %q", got)
	}
}

func TestRejectsPolling(t *testing.T) {
	url := newTestServer(t, &Server{})
	res, err := http.Get("http" + strings.TrimPrefix(strings.Replace(url, "websocket", "polling", 1), "ws"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d", res.StatusCode)
	}
}
