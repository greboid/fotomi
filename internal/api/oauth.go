package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"sync"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"g5d.dev/fotomi/internal/store"
)

const (
	cookieOAuthState    = "immich_oauth_state"
	cookieOAuthVerifier = "immich_oauth_code_verifier"
	mobileRedirectURI   = "app.immich:///oauth-callback"
)

type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	Scopes       []string
	ButtonText   string
	AutoLaunch   bool
	// MobileRedirectOverride substitutes /api/oauth/mobile-redirect for the Immich app's custom-scheme
	// redirect URI, for providers that only accept http(s) redirect URIs.
	MobileRedirectOverride bool
}

// oidcClient lazily discovers the provider so fotomi can start while the provider is unavailable.
type oidcClient struct {
	config   OIDCConfig
	mu       sync.Mutex
	provider *oidc.Provider
}

func (o *oidcClient) get(ctx context.Context) (*oidc.Provider, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider == nil {
		p, err := oidc.NewProvider(ctx, o.config.Issuer)
		if err != nil {
			return nil, fmt.Errorf("discovering OIDC provider: %w", err)
		}
		o.provider = p
	}
	return o.provider, nil
}

func (o *oidcClient) oauth2Config(p *oidc.Provider, redirectURI string) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     o.config.ClientID,
		ClientSecret: o.config.ClientSecret,
		Endpoint:     p.Endpoint(),
		RedirectURL:  redirectURI,
		Scopes:       o.config.Scopes,
	}
}

func (s *Server) redirectURI(r *http.Request, requested string) string {
	if s.oidc.config.MobileRedirectOverride && requested == mobileRedirectURI {
		return s.baseURL(r) + "/api/oauth/mobile-redirect"
	}
	return requested
}

func (s *Server) baseURL(r *http.Request) string {
	if s.config.PublicURL != "" {
		return strings.TrimSuffix(s.config.PublicURL, "/")
	}
	scheme := "http"
	if isSecure(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) setOAuthCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   isSecure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURI   string `json:"redirectUri"`
		State         string `json:"state"`
		CodeChallenge string `json:"codeChallenge"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.RedirectURI == "" {
		writeError(w, http.StatusBadRequest, "redirectUri is required")
		return
	}
	provider, err := s.oidc.get(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}

	// The mobile apps supply their own state and PKCE challenge; browsers rely on cookies.
	state := req.State
	if state == "" {
		state = oauth2.GenerateVerifier()
		s.setOAuthCookie(w, r, cookieOAuthState, state, 600)
	}
	challenge := req.CodeChallenge
	if challenge == "" {
		verifier := oauth2.GenerateVerifier()
		s.setOAuthCookie(w, r, cookieOAuthVerifier, verifier, 600)
		challenge = oauth2.S256ChallengeFromVerifier(verifier)
	}

	authURL := s.oidc.oauth2Config(provider, s.redirectURI(r, req.RedirectURI)).AuthCodeURL(state,
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)
	writeJSON(w, http.StatusCreated, map[string]string{"url": authURL})
}

type oidcClaims struct {
	Subject           string `json:"sub"`
	Email             string `json:"email"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
}

func cookieValue(r *http.Request, name string) string {
	if c, err := r.Cookie(name); err == nil {
		return c.Value
	}
	return ""
}

func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL          string `json:"url"`
		State        string `json:"state"`
		CodeVerifier string `json:"codeVerifier"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	callback, err := url.Parse(req.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid callback URL")
		return
	}
	q := callback.Query()
	if e := q.Get("error"); e != "" {
		writeError(w, http.StatusBadRequest, "OAuth error: "+strings.TrimSpace(e+" "+q.Get("error_description")))
		return
	}

	expectedState := req.State
	if expectedState == "" {
		expectedState = cookieValue(r, cookieOAuthState)
	}
	verifier := req.CodeVerifier
	if verifier == "" {
		verifier = cookieValue(r, cookieOAuthVerifier)
	}
	if expectedState == "" || q.Get("state") != expectedState {
		writeError(w, http.StatusBadRequest, "OAuth state mismatch")
		return
	}
	if verifier == "" || q.Get("code") == "" {
		writeError(w, http.StatusBadRequest, "Missing OAuth code or verifier")
		return
	}
	s.setOAuthCookie(w, r, cookieOAuthState, "", -1)
	s.setOAuthCookie(w, r, cookieOAuthVerifier, "", -1)

	provider, err := s.oidc.get(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}
	redirectURI, _, _ := strings.Cut(req.URL, "?")
	oauthConfig := s.oidc.oauth2Config(provider, s.redirectURI(r, redirectURI))
	token, err := oauthConfig.Exchange(r.Context(), q.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		slog.Warn("OIDC code exchange failed", "error", err)
		writeError(w, http.StatusUnauthorized, "Unable to complete OAuth login")
		return
	}
	claims, err := s.claims(r.Context(), provider, token)
	if err != nil {
		slog.Warn("OIDC token validation failed", "error", err)
		writeError(w, http.StatusUnauthorized, "Unable to complete OAuth login")
		return
	}

	user, err := s.userForClaims(r.Context(), claims)
	if err != nil {
		if userErr, ok := errors.AsType[userError](err); ok {
			writeError(w, http.StatusBadRequest, userErr.Error())
			return
		}
		internalError(w, r, err)
		return
	}
	res, err := s.startSession(w, r, user)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) claims(ctx context.Context, provider *oidc.Provider, token *oauth2.Token) (*oidcClaims, error) {
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errors.New("token response has no id_token")
	}
	idToken, err := provider.Verifier(&oidc.Config{ClientID: s.oidc.config.ClientID}).Verify(ctx, rawIDToken)
	if err != nil {
		return nil, err
	}
	var claims oidcClaims
	if err := idToken.Claims(&claims); err != nil {
		return nil, err
	}
	if claims.Email == "" {
		info, err := provider.UserInfo(ctx, oauth2.StaticTokenSource(token))
		if err != nil {
			return nil, fmt.Errorf("fetching userinfo: %w", err)
		}
		if info.Subject != claims.Subject {
			return nil, errors.New("userinfo subject does not match id_token")
		}
		if err := info.Claims(&claims); err != nil {
			return nil, err
		}
	}
	return &claims, nil
}

type userError string

func (e userError) Error() string { return string(e) }

// All users are currently admins.
func (s *Server) userForClaims(ctx context.Context, claims *oidcClaims) (*store.User, error) {
	if claims.Subject == "" {
		return nil, userError("OAuth profile has no subject")
	}
	user, err := s.store.UserByOAuthID(ctx, claims.Subject)
	if err == nil {
		return user, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	if _, err := mail.ParseAddress(claims.Email); err != nil {
		return nil, userError("OAuth profile does not have a valid email address")
	}
	user, err = s.store.UserByEmail(ctx, claims.Email)
	switch {
	case err == nil && user.OAuthID == "":
		if err := s.store.LinkOAuthID(ctx, user.ID, claims.Subject); err != nil {
			return nil, err
		}
		user.OAuthID = claims.Subject
		return user, nil
	case err == nil:
		return nil, userError("Email is already linked to another OAuth account")
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}

	name := cmp.Or(claims.Name, claims.PreferredUsername, strings.Split(claims.Email, "@")[0])
	user, err = s.store.CreateUser(ctx, claims.Email, name, claims.Subject, true)
	if err != nil {
		return nil, err
	}
	slog.Info("Created user from OIDC login", "user", user.ID, "email", user.Email)
	return user, nil
}

func (s *Server) oauthMobileRedirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, mobileRedirectURI+"?"+r.URL.RawQuery, http.StatusTemporaryRedirect)
}
