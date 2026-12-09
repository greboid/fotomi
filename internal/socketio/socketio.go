// Package socketio is a minimal Socket.IO v5 server: websocket transport, default namespace and server-to-client events only.
package socketio

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultPingInterval = 25 * time.Second
	defaultPingTimeout  = 20 * time.Second
	maxPayload          = 1 << 20
	writeTimeout        = 10 * time.Second
	sendBuffer          = 256
)

type Identity struct {
	UserID    string
	SessionID string
}

type Server struct {
	// Unauthenticated clients are sent an "error" event and disconnected, as Immich does.
	Authenticate func(r *http.Request) (Identity, bool)
	OnConnect    func(c *Conn)
	// OriginPatterns lists additional allowed Origin hosts; same-host and Origin-less requests are always allowed.
	OriginPatterns []string
	PingInterval   time.Duration
	PingTimeout    time.Duration

	mu    sync.Mutex
	conns map[*Conn]struct{}
}

type Conn struct {
	Identity
	sid       string
	out       chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

// Emit disconnects clients that are not keeping up.
func (c *Conn) Emit(event string, args ...any) {
	packet, err := eventPacket(event, args)
	if err != nil {
		slog.Error("Unable to encode socket.io event", "event", event, "error", err)
		return
	}
	c.send(packet)
}

func (c *Conn) send(packet []byte) {
	select {
	case <-c.done:
	case c.out <- packet:
	default:
		slog.Warn("Socket.IO client too slow, disconnecting", "user", c.UserID)
		c.close()
	}
}

func (c *Conn) close() {
	c.closeOnce.Do(func() { close(c.done) })
}

func eventPacket(event string, args []any) ([]byte, error) {
	data, err := json.Marshal(append([]any{event}, args...))
	if err != nil {
		return nil, err
	}
	return append([]byte("42"), data...), nil
}

func (s *Server) Emit(userID, event string, args ...any) {
	packet, err := eventPacket(event, args)
	if err != nil {
		slog.Error("Unable to encode socket.io event", "event", event, "error", err)
		return
	}
	for _, c := range s.matching(func(c *Conn) bool { return c.UserID == userID }) {
		c.send(packet)
	}
}

func (s *Server) DisconnectSession(sessionID string) {
	for _, c := range s.matching(func(c *Conn) bool { return c.SessionID == sessionID }) {
		c.close()
	}
}

func (s *Server) matching(fn func(*Conn) bool) []*Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	var res []*Conn
	for c := range s.conns {
		if fn(c) {
			res = append(res, c)
		}
	}
	return res
}

func (s *Server) add(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = map[*Conn]struct{}{}
	}
	s.conns[c] = struct{}{}
}

func (s *Server) remove(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, c)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("EIO") != "4" {
		writeEngineError(w, 5, "Unsupported protocol version")
		return
	}
	if q.Get("transport") != "websocket" {
		writeEngineError(w, 0, "Transport unknown")
		return
	}
	identity, authenticated := s.Authenticate(r)

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: s.OriginPatterns})
	if err != nil {
		slog.Debug("Socket.IO upgrade failed", "error", err)
		return
	}
	ws.SetReadLimit(maxPayload)
	// The request context ends when the handler returns, so the connection gets its own.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()

	pingInterval, pingTimeout := cmp.Or(s.PingInterval, defaultPingInterval), cmp.Or(s.PingTimeout, defaultPingTimeout)
	c := &Conn{Identity: identity, sid: rand.Text(), out: make(chan []byte, sendBuffer), done: make(chan struct{})}
	open, _ := json.Marshal(map[string]any{
		"sid":          c.sid,
		"upgrades":     []string{},
		"pingInterval": pingInterval.Milliseconds(),
		"pingTimeout":  pingTimeout.Milliseconds(),
		"maxPayload":   maxPayload,
	})
	if err := write(ctx, ws, append([]byte("0"), open...)); err != nil {
		_ = ws.CloseNow()
		return
	}

	var awaitingPong atomic.Bool
	go func() {
		defer cancel()
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.done:
				s.remove(c)
				for flushed := false; !flushed; {
					select {
					case packet := <-c.out:
						_ = write(ctx, ws, packet)
					default:
						flushed = true
					}
				}
				// Tell the client the disconnect was deliberate, so it does not reconnect.
				_ = write(ctx, ws, []byte("41"))
				_ = ws.Close(websocket.StatusNormalClosure, "")
				return
			case packet := <-c.out:
				if err := write(ctx, ws, packet); err != nil {
					return
				}
			case <-ticker.C:
				if awaitingPong.Swap(true) {
					slog.Debug("Socket.IO ping timeout", "user", c.UserID)
					_ = ws.CloseNow()
					return
				}
				if err := write(ctx, ws, []byte("2")); err != nil {
					return
				}
			}
		}
	}()

	joined := false
	defer func() {
		s.remove(c)
		c.close()
		_ = ws.CloseNow()
	}()
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText || len(data) == 0 {
			continue
		}
		switch data[0] {
		case '1': // close
			return
		case '3': // pong
			awaitingPong.Store(false)
		case '4': // message, carrying a Socket.IO packet
			packet := data[1:]
			if len(packet) == 0 {
				continue
			}
			switch packet[0] {
			case '0': // namespace connect
				if len(packet) > 1 && packet[1] == '/' {
					nsp, _, _ := strings.Cut(string(packet[1:]), ",")
					c.send([]byte("44" + nsp + `,{"message":"Invalid namespace"}`))
					continue
				}
				if joined {
					continue
				}
				ack, _ := json.Marshal(map[string]string{"sid": c.sid})
				c.send(append([]byte("40"), ack...))
				if !authenticated {
					c.Emit("error", "unauthorized")
					c.close()
					continue
				}
				joined = true
				s.add(c)
				if s.OnConnect != nil {
					s.OnConnect(c)
				}
			case '1': // namespace disconnect
				return
			}
		}
	}
}

func write(ctx context.Context, ws *websocket.Conn, packet []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return ws.Write(ctx, websocket.MessageText, packet)
}

func writeEngineError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message})
}
