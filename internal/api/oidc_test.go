package api

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// fakeProvider issues codes on demand rather than via a login page.
type fakeProvider struct {
	t     *testing.T
	srv   *httptest.Server
	key   *rsa.PrivateKey
	mu    sync.Mutex
	codes map[string]issuedCode
	// omitEmail leaves the email out of the ID token so it must be fetched from userinfo.
	omitEmail bool
}

type issuedCode struct {
	challenge   string
	redirectURI string
	claims      map[string]any
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{t: t, key: key, codes: map[string]issuedCode{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                p.srv.URL,
			"authorization_endpoint":                p.srv.URL + "/authorize",
			"token_endpoint":                        p.srv.URL + "/token",
			"jwks_uri":                              p.srv.URL + "/jwks",
			"userinfo_endpoint":                     p.srv.URL + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "test",
			"n": b64(key.N.Bytes()),
			"e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("GET /userinfo", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		claims, ok := p.codes[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeJSON(w, http.StatusOK, claims.claims)
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func b64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func (p *fakeProvider) issue(authURL string, claims map[string]any) (code, state string) {
	p.t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		p.t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		p.t.Fatalf("authorization URL lacks PKCE: %s", authURL)
	}
	code = rand.Text()
	p.mu.Lock()
	p.codes[code] = issuedCode{challenge: q.Get("code_challenge"), redirectURI: q.Get("redirect_uri"), claims: claims}
	p.mu.Unlock()
	return code, q.Get("state")
}

func (p *fakeProvider) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p.mu.Lock()
	issued, ok := p.codes[r.PostForm.Get("code")]
	p.mu.Unlock()
	switch {
	case !ok:
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	case oauth2.S256ChallengeFromVerifier(r.PostForm.Get("code_verifier")) != issued.challenge:
		http.Error(w, `{"error":"invalid_grant","error_description":"pkce"}`, http.StatusBadRequest)
		return
	case r.PostForm.Get("redirect_uri") != issued.redirectURI:
		http.Error(w, `{"error":"invalid_grant","error_description":"redirect_uri"}`, http.StatusBadRequest)
		return
	}

	claims := map[string]any{
		"iss": p.srv.URL,
		"aud": "fotomi",
		"iat": time.Now().Unix(),
		"exp": time.Now().Add(time.Hour).Unix(),
	}
	for k, v := range issued.claims {
		if k != "email" || !p.omitEmail {
			claims[k] = v
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": r.PostForm.Get("code"),
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     p.sign(claims),
	})
}

func (p *fakeProvider) sign(claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "test", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	signingInput := b64(header) + "." + b64(payload)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, digest[:])
	if err != nil {
		p.t.Fatal(err)
	}
	return signingInput + "." + b64(sig)
}

func TestOAuthBrowserFlow(t *testing.T) {
	ts := newTestServer(t, nil)
	jar, _ := cookiejar.New(nil)
	ts.client.Jar = jar

	var authorize map[string]string
	if code := ts.do(http.MethodPost, "/api/oauth/authorize",
		map[string]string{"redirectUri": ts.srv.URL + "/auth/login"}, &authorize); code != http.StatusCreated {
		t.Fatalf("authorize: got %d", code)
	}
	code, state := ts.provider.issue(authorize["url"], map[string]any{
		"sub": "alice", "email": "alice@example.com", "name": "Alice",
	})

	var login loginResponse
	if status := ts.do(http.MethodPost, "/api/oauth/callback", map[string]string{
		"url": ts.srv.URL + "/auth/login?code=" + code + "&state=" + state,
	}, &login); status != http.StatusCreated {
		t.Fatalf("callback: got %d", status)
	}
	if login.UserEmail != "alice@example.com" || login.Name != "Alice" || !login.IsAdmin || login.AccessToken == "" {
		t.Fatalf("unexpected login response: %+v", login)
	}

	var me userAdminDTO
	if status := ts.do(http.MethodGet, "/api/users/me", nil, &me); status != http.StatusOK || me.OAuthID != "alice" {
		t.Fatalf("/users/me: got %d %+v", status, me)
	}
}

func TestOAuthMobileFlow(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.provider.omitEmail = true

	loginWith := func(subject string) loginResponse {
		t.Helper()
		verifier := oauth2.GenerateVerifier()
		var authorize map[string]string
		ts.do(http.MethodPost, "/api/oauth/authorize", map[string]string{
			"redirectUri":   mobileRedirectURI,
			"state":         "mobile-state",
			"codeChallenge": oauth2.S256ChallengeFromVerifier(verifier),
		}, &authorize)
		code, state := ts.provider.issue(authorize["url"], map[string]any{"sub": subject, "email": subject + "@example.com"})
		if state != "mobile-state" {
			t.Fatalf("client state not passed through: %q", state)
		}
		var login loginResponse
		if status := ts.do(http.MethodPost, "/api/oauth/callback", map[string]string{
			"url":          mobileRedirectURI + "?code=" + code + "&state=" + state,
			"state":        state,
			"codeVerifier": verifier,
		}, &login); status != http.StatusCreated {
			t.Fatalf("callback: got %d", status)
		}
		return login
	}

	first := loginWith("bob")
	second := loginWith("bob")
	if first.UserID != second.UserID || first.UserEmail != "bob@example.com" {
		t.Fatalf("expected the same user to be reused: %+v %+v", first, second)
	}
	if first.AccessToken == second.AccessToken {
		t.Fatal("expected a new session per login")
	}
	if other := loginWith("carol"); other.UserID == first.UserID || !other.IsAdmin {
		t.Fatalf("expected a separate admin user: %+v", other)
	}
}

func TestOAuthMobileRedirectOverride(t *testing.T) {
	ts := newTestServer(t, func(c *Config) {
		c.PublicURL = "https://photos.example.com/"
		c.OIDC.MobileRedirectOverride = true
	})
	verifier := oauth2.GenerateVerifier()
	var authorize map[string]string
	ts.do(http.MethodPost, "/api/oauth/authorize", map[string]string{
		"redirectUri":   mobileRedirectURI,
		"state":         "s",
		"codeChallenge": oauth2.S256ChallengeFromVerifier(verifier),
	}, &authorize)
	u, _ := url.Parse(authorize["url"])
	if got := u.Query().Get("redirect_uri"); got != "https://photos.example.com/api/oauth/mobile-redirect" {
		t.Fatalf("redirect_uri = %q", got)
	}

	code, _ := ts.provider.issue(authorize["url"], map[string]any{"sub": "dave", "email": "dave@example.com"})
	ts.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := ts.client.Get(ts.srv.URL + "/api/oauth/mobile-redirect?code=" + code + "&state=s")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	location := res.Header.Get("Location")
	if res.StatusCode != http.StatusTemporaryRedirect || location != mobileRedirectURI+"?code="+code+"&state=s" {
		t.Fatalf("mobile redirect: got %d %q", res.StatusCode, location)
	}

	if status := ts.do(http.MethodPost, "/api/oauth/callback", map[string]string{
		"url": location, "state": "s", "codeVerifier": verifier,
	}, nil); status != http.StatusCreated {
		t.Fatalf("callback: got %d", status)
	}
}

func TestOAuthRejectsBadState(t *testing.T) {
	ts := newTestServer(t, nil)
	verifier := oauth2.GenerateVerifier()
	var authorize map[string]string
	ts.do(http.MethodPost, "/api/oauth/authorize", map[string]string{
		"redirectUri":   mobileRedirectURI,
		"state":         "expected",
		"codeChallenge": oauth2.S256ChallengeFromVerifier(verifier),
	}, &authorize)
	code, _ := ts.provider.issue(authorize["url"], map[string]any{"sub": "eve", "email": "eve@example.com"})

	for name, body := range map[string]map[string]string{
		"state mismatch": {"url": mobileRedirectURI + "?code=" + code + "&state=forged", "state": "expected", "codeVerifier": verifier},
		"no state":       {"url": mobileRedirectURI + "?code=" + code, "codeVerifier": verifier},
		"wrong verifier": {"url": mobileRedirectURI + "?code=" + code + "&state=expected", "state": "expected", "codeVerifier": oauth2.GenerateVerifier()},
		"provider error": {"url": mobileRedirectURI + "?error=access_denied&state=expected", "state": "expected", "codeVerifier": verifier},
	} {
		if status := ts.do(http.MethodPost, "/api/oauth/callback", body, nil); status < 400 || status >= 500 {
			t.Errorf("%s: got %d", name, status)
		}
	}
}
