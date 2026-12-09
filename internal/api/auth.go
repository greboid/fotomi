package api

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"time"

	"g5d.dev/fotomi/internal/store"
)

const (
	cookieAccessToken     = "immich_access_token"
	cookieAuthType        = "immich_auth_type"
	cookieIsAuthenticated = "immich_is_authenticated"
	cookieMaxAge          = 400 * 24 * time.Hour
)

type authContextKey struct{}

type authInfo struct {
	user    *store.User
	session *store.Session
	token   string
}

func auth(r *http.Request) *authInfo {
	return r.Context().Value(authContextKey{}).(*authInfo)
}

func tokenFromRequest(r *http.Request) string {
	for _, h := range []string{"x-immich-user-token", "x-immich-session-token"} {
		if v := r.Header.Get(h); v != "" {
			return v
		}
	}
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(v)
	}
	if c, err := r.Cookie(cookieAccessToken); err == nil && c.Value != "" {
		return c.Value
	}
	return r.URL.Query().Get("sessionKey")
}

var errNoToken = errors.New("authentication required")

// authenticate returns errNoToken or store.ErrNotFound if unauthenticated.
func (s *Server) authenticate(r *http.Request) (*authInfo, error) {
	token := tokenFromRequest(r)
	if token == "" {
		return nil, errNoToken
	}
	session, user, err := s.store.UserForToken(r.Context(), token)
	if err != nil {
		return nil, err
	}
	return &authInfo{user: user, session: session, token: token}, nil
}

func (s *Server) authenticated(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info, err := s.authenticate(r)
		switch {
		case errors.Is(err, errNoToken):
			writeError(w, http.StatusUnauthorized, "Authentication required")
			return
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusUnauthorized, "Invalid user token")
			return
		case err != nil:
			internalError(w, r, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), authContextKey{}, info)))
	})
}

type loginResponse struct {
	AccessToken          string `json:"accessToken"`
	UserID               string `json:"userId"`
	UserEmail            string `json:"userEmail"`
	Name                 string `json:"name"`
	IsAdmin              bool   `json:"isAdmin"`
	ProfileImagePath     string `json:"profileImagePath"`
	ShouldChangePassword bool   `json:"shouldChangePassword"`
	IsOnboarded          bool   `json:"isOnboarded"`
}

func (s *Server) passwordLoginDisabled(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusUnauthorized, "Password login has been disabled")
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, user *store.User) (*loginResponse, error) {
	token := rand.Text() + rand.Text()
	deviceType, deviceOS := deviceInfo(r)
	if _, err := s.store.CreateSession(r.Context(), token, user.ID, deviceType, deviceOS); err != nil {
		return nil, err
	}

	expires := time.Now().Add(cookieMaxAge)
	for _, c := range []*http.Cookie{
		{Name: cookieAccessToken, Value: token, HttpOnly: true},
		{Name: cookieAuthType, Value: "oauth", HttpOnly: true},
		{Name: cookieIsAuthenticated, Value: "true"},
	} {
		c.Path = "/"
		c.Expires = expires
		c.Secure = isSecure(r)
		c.SameSite = http.SameSiteLaxMode
		http.SetCookie(w, c)
	}

	return &loginResponse{
		AccessToken: token,
		UserID:      user.ID,
		UserEmail:   user.Email,
		Name:        user.Name,
		IsAdmin:     user.IsAdmin,
		IsOnboarded: true,
	}, nil
}

func isSecure(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

func deviceInfo(r *http.Request) (deviceType, deviceOS string) {
	ua := r.UserAgent()
	switch {
	case strings.Contains(ua, "Immich_Android"):
		return "Mobile", "Android"
	case strings.Contains(ua, "Immich_iOS"):
		return "Mobile", "iOS"
	}
	return "Browser", ""
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteSession(r.Context(), auth(r).token); err != nil {
		internalError(w, r, err)
		return
	}
	s.sockets.DisconnectSession(auth(r).session.ID)
	for _, name := range []string{cookieAccessToken, cookieAuthType, cookieIsAuthenticated} {
		http.SetCookie(w, &http.Cookie{Name: name, Path: "/", MaxAge: -1})
	}
	writeJSON(w, http.StatusOK, map[string]any{"successful": true, "redirectUri": "/auth/login"})
}

func (s *Server) validateToken(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"authStatus": true})
}

func (s *Server) authStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"pinCode":    false,
		"password":   true,
		"isElevated": false,
	})
}
