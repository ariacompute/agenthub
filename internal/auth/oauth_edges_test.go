package auth

// The provider happy paths and the wechat/github/google error table live in
// oauth_test.go and oauth_providers_test.go. This file walks the remaining arms:
// one failing HTTP leg per provider, OIDC discovery that cannot be performed,
// and the account resolution branches of CompleteOAuth. Every exchange talks to
// an httptest server through the same package-level endpoint variables the
// production defaults use, so nothing here reaches the network.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// withWechatBase repoints the WeChat API origin at an arbitrary URL.
func withWechatBase(t *testing.T, base string) {
	t.Helper()
	old := wechatAPIBase
	wechatAPIBase = base
	t.Cleanup(func() { wechatAPIBase = old })
}

// deadServer returns the URL of a server that has already been shut down, so a
// request to it fails in the transport rather than in URL parsing.
func deadServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()
	return url
}

// googleWithUserinfo serves the token leg and the given userinfo answer.
func googleWithUserinfo(t *testing.T, status int, body string) {
	t.Helper()
	overrideVars(t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/token") {
				w.Write([]byte(`{"access_token":"T"}`))
				return
			}
			if status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		googleTokenURL, googleUserinfoURL = srv.URL+"/token", srv.URL+"/userinfo"
	})
}

// ---------------------------------------------------------------------------
// google / github failing legs
// ---------------------------------------------------------------------------

func TestGoogleExchangeUserinfoFails(t *testing.T) {
	googleWithUserinfo(t, http.StatusInternalServerError, "")
	p := &googleProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "vrf", "https://cb"); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestGithubExchangeTokenFails(t *testing.T) {
	overrideVars(t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)
		githubTokenURL = srv.URL
	})
	p := &githubProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "vrf", "https://cb"); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestGithubExchangeUserinfoFails(t *testing.T) {
	overrideVars(t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/access_token") {
				w.Write([]byte(`{"access_token":"T"}`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		githubTokenURL, githubUserURL = srv.URL+"/access_token", srv.URL+"/user"
	})
	p := &githubProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "vrf", "https://cb"); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

// A GitHub profile with an id but neither a name nor a login is still usable:
// the subject is the id and the display name is allowed to stay empty.
func TestGithubExchangeWithNoNameAtAll(t *testing.T) {
	overrideVars(t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/access_token"):
				w.Write([]byte(`{"access_token":"T"}`))
			case strings.HasSuffix(r.URL.Path, "/user"):
				w.Write([]byte(`{"id":9}`))
			case strings.HasSuffix(r.URL.Path, "/emails"):
				w.Write([]byte(`[]`))
			}
		}))
		t.Cleanup(srv.Close)
		githubTokenURL, githubUserURL, githubEmailsURL = srv.URL+"/access_token", srv.URL+"/user", srv.URL+"/emails"
	})
	p := &githubProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	id, err := p.Exchange(context.Background(), "code", "vrf", "https://cb")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if id.Subject != "9" || id.Name != "" {
		t.Fatalf("identity = %+v, want subject 9 and an empty name", id)
	}
}

// ---------------------------------------------------------------------------
// generic OIDC
// ---------------------------------------------------------------------------

func TestOIDCExchangeWithoutTokenEndpoint(t *testing.T) {
	// Discovery already ran elsewhere and found no token endpoint; the exchange
	// must fail instead of posting to an empty URL.
	p := &oidcProvider{
		cfg:      ProviderConfig{ClientID: "a", ClientSecret: "b", Issuer: "http://127.0.0.1:0"},
		endpoint: oidcEndpoints{},
	}
	if _, err := p.Exchange(context.Background(), "code", "vrf", "https://cb"); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestOIDCExchangeTokenFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	p := &oidcProvider{
		cfg:      ProviderConfig{ClientID: "a", ClientSecret: "b"},
		endpoint: oidcEndpoints{Token: srv.URL + "/token"},
	}
	if _, err := p.Exchange(context.Background(), "code", "vrf", "https://cb"); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestOIDCExchangeUserinfoFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Write([]byte(`{"access_token":"T"}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	p := &oidcProvider{
		cfg:      ProviderConfig{ClientID: "a", ClientSecret: "b"},
		endpoint: oidcEndpoints{Token: srv.URL + "/token", Userinfo: srv.URL + "/userinfo"},
	}
	if _, err := p.Exchange(context.Background(), "code", "vrf", "https://cb"); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestOIDCDiscoveryIsFetchedOnce(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Write([]byte(`{"authorization_endpoint":"https://op.example/authorize"}`))
	}))
	defer srv.Close()
	p := &oidcProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b", Issuer: srv.URL}}

	first := p.AuthURL("st", "vrf", "https://cb")
	second := p.AuthURL("st", "vrf", "https://cb")
	if first == "" || first != second {
		t.Fatalf("auth urls = %q / %q, want the same non-empty url", first, second)
	}
	if hits != 1 {
		t.Fatalf("discovery hits = %d, want the document cached after the first call", hits)
	}
}

func TestOIDCDiscoveryWithAnUnbuildableIssuer(t *testing.T) {
	// A control character makes the request itself invalid, which is a
	// different arm from "the issuer is down".
	p := &oidcProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b", Issuer: "http://issuer\x7f.example"}}
	if got := p.AuthURL("st", "vrf", "https://cb"); got != "" {
		t.Fatalf("auth url = %q, want empty when the discovery request cannot be built", got)
	}
}

func TestOIDCDiscoveryWithANonOKAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	p := &oidcProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b", Issuer: srv.URL}}
	if got := p.AuthURL("st", "vrf", "https://cb"); got != "" {
		t.Fatalf("auth url = %q, want empty when discovery is refused", got)
	}
}

// ---------------------------------------------------------------------------
// wechat failing legs
// ---------------------------------------------------------------------------

func TestWeChatExchangeWithoutAnySubject(t *testing.T) {
	withWechatServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/sns/oauth2/access_token") {
			w.Write([]byte(`{"access_token":"AT"}`))
			return
		}
		w.Write([]byte(`{}`))
	})
	p := &wechatProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "", ""); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestWeChatExchangeWithAnUnbuildableTokenRequest(t *testing.T) {
	withWechatBase(t, "http://wechat\x7f.example")
	p := &wechatProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "", ""); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestWeChatExchangeWithAnUnreachableTokenEndpoint(t *testing.T) {
	withWechatBase(t, deadServer(t))
	p := &wechatProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "", ""); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestWeChatExchangeWithAnUnbuildableUserinfoRequest(t *testing.T) {
	withWechatServer(t, func(w http.ResponseWriter, r *http.Request) {
		// The token leg answers, then the origin becomes unparseable, so the
		// follow-up request cannot even be constructed.
		wechatAPIBase = "http://wechat\x7f.example"
		w.Write([]byte(`{"access_token":"AT","openid":"O"}`))
	})
	p := &wechatProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "", ""); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestWeChatExchangeWithAnUnreachableUserinfoEndpoint(t *testing.T) {
	dead := deadServer(t)
	withWechatServer(t, func(w http.ResponseWriter, r *http.Request) {
		wechatAPIBase = dead
		w.Write([]byte(`{"access_token":"AT","openid":"O"}`))
	})
	p := &wechatProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "", ""); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

func TestWeChatExchangeWithUnparseableUserinfo(t *testing.T) {
	withWechatServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/sns/oauth2/access_token") {
			w.Write([]byte(`{"access_token":"AT","openid":"O"}`))
			return
		}
		w.Write([]byte(`not-json`))
	})
	p := &wechatProvider{cfg: ProviderConfig{ClientID: "a", ClientSecret: "b"}}
	if _, err := p.Exchange(context.Background(), "code", "", ""); err != ErrOAuthFailed {
		t.Fatalf("exchange err = %v, want ErrOAuthFailed", err)
	}
}

// ---------------------------------------------------------------------------
// the two HTTP helpers, on their own
// ---------------------------------------------------------------------------

func TestTokenRequestWithAnUnbuildableEndpoint(t *testing.T) {
	if _, err := tokenRequest(context.Background(), "http://token\x7f.example", nil); err == nil {
		t.Fatal("a URL with a control character must be refused before any I/O")
	}
}

func TestTokenRequestWithAnUnreachableEndpoint(t *testing.T) {
	if _, err := tokenRequest(context.Background(), deadServer(t), nil); err == nil {
		t.Fatal("a closed server must surface as an error")
	}
}

func TestTokenRequestWithUnparseableBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`<html>nope</html>`))
	}))
	defer srv.Close()
	if _, err := tokenRequest(context.Background(), srv.URL, nil); err == nil {
		t.Fatal("a non-JSON token answer must surface as an error")
	}
}

func TestUserinfoRequestWithAnUnbuildableEndpoint(t *testing.T) {
	if err := userinfoRequest(context.Background(), "http://userinfo\x7f.example", "T", &struct{}{}); err == nil {
		t.Fatal("a URL with a control character must be refused before any I/O")
	}
}

func TestUserinfoRequestWithAnUnreachableEndpoint(t *testing.T) {
	if err := userinfoRequest(context.Background(), deadServer(t), "T", &struct{}{}); err == nil {
		t.Fatal("a closed server must surface as an error")
	}
}

// ---------------------------------------------------------------------------
// CompleteOAuth: account resolution
// ---------------------------------------------------------------------------

// oauthService builds a service whose user/session/oauth stores are replaceable.
func oauthService(users UserStore, sessions SessionStore, oauth OAuthStore) *Service {
	return New(users, sessions, oauth, nil, nil, Options{
		TTL: time.Hour,
		OAuth: OAuthConfig{
			Enabled: true,
			Google:  ProviderConfig{ClientID: "g-id", ClientSecret: "g-sec"},
			WeChat:  ProviderConfig{ClientID: "wx-id", ClientSecret: "wx-sec"},
		},
	})
}

func TestCompleteOAuthFailsWhenTheExchangeFails(t *testing.T) {
	overrideVars(t, func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		}))
		t.Cleanup(srv.Close)
		googleTokenURL = srv.URL
	})
	svc := oauthService(newMemUserStore(), newMemSessionStore(), &memOAuthStore{})
	if _, err := svc.CompleteOAuth(context.Background(), "google", "code", "vrf", "https://cb", "ua", "127.0.0.1"); err != ErrOAuthFailed {
		t.Fatalf("err = %v, want the provider failure", err)
	}
}

func TestCompleteOAuthRequiresAnEmailOutsideWeChat(t *testing.T) {
	googleWithUserinfo(t, http.StatusOK, `{"sub":"NOEMAIL"}`)
	users := newMemUserStore()
	svc := oauthService(users, newMemSessionStore(), &memOAuthStore{})
	if _, err := svc.CompleteOAuth(context.Background(), "google", "code", "vrf", "https://cb", "ua", "127.0.0.1"); err != ErrOAuthNoEmail {
		t.Fatalf("err = %v, want ErrOAuthNoEmail", err)
	}
	if got, _ := users.Count(context.Background()); got != 0 {
		t.Fatalf("user count = %d, want no account created", got)
	}
}

// An existing local account with the provider's (vouched for) address is linked
// instead of duplicated.
func TestCompleteOAuthLinksAnExistingAddress(t *testing.T) {
	googleWithUserinfo(t, http.StatusOK, `{"sub":"NEWSUB","email":"Link@Example.com","name":"G"}`)
	users := newMemUserStore()
	ctx := context.Background()
	if err := users.Create(ctx, &User{
		ID: "user-local", Email: "link@example.com", Name: "Local", Status: StatusActive,
	}); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	svc := oauthService(users, newMemSessionStore(), &memOAuthStore{})

	login, err := svc.CompleteOAuth(ctx, "google", "code", "vrf", "https://cb", "ua", "127.0.0.1")
	if err != nil {
		t.Fatalf("complete oauth: %v", err)
	}
	if login.User.ID != "user-local" || login.Created {
		t.Fatalf("login = %+v, want the existing account and Created=false", login)
	}
}

func TestCompleteOAuthNameFallsBackToTheLocalPart(t *testing.T) {
	googleWithUserinfo(t, http.StatusOK, `{"sub":"S","email":"Person@Example.com"}`)
	svc := oauthService(newMemUserStore(), newMemSessionStore(), &memOAuthStore{})
	login, err := svc.CompleteOAuth(context.Background(), "google", "code", "vrf", "https://cb", "ua", "127.0.0.1")
	if err != nil {
		t.Fatalf("complete oauth: %v", err)
	}
	if login.User.Name != "person" || login.User.Email != "person@example.com" {
		t.Fatalf("user = %+v, want the normalised local part as name", login.User)
	}
}

func TestCompleteOAuthWeChatNameFallsBackToALabel(t *testing.T) {
	withWechatServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/sns/oauth2/access_token") {
			w.Write([]byte(`{"access_token":"AT","openid":"O","unionid":"U"}`))
			return
		}
		w.Write([]byte(`{"openid":"O","nickname":""}`))
	})
	svc := oauthService(newMemUserStore(), newMemSessionStore(), &memOAuthStore{})
	login, err := svc.CompleteOAuth(context.Background(), "wechat", "code", "vrf", "https://cb", "ua", "127.0.0.1")
	if err != nil {
		t.Fatalf("complete oauth: %v", err)
	}
	if login.User.Name != "WeChat User" {
		t.Fatalf("name = %q, want the label", login.User.Name)
	}
}

func TestCompleteOAuthCountFailureAbortsProvisioning(t *testing.T) {
	googleWithUserinfo(t, http.StatusOK, `{"sub":"S","email":"c@example.com"}`)
	users := &errUserStore{memUserStore: newMemUserStore(), countErr: errStoreDown}
	svc := oauthService(users, newMemSessionStore(), &memOAuthStore{})
	if _, err := svc.CompleteOAuth(context.Background(), "google", "code", "vrf", "https://cb", "ua", "127.0.0.1"); !errors.Is(err, errStoreDown) {
		t.Fatalf("err = %v, want %v", err, errStoreDown)
	}
}

func TestCompleteOAuthRefusesADisabledAccount(t *testing.T) {
	withWechatServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/sns/oauth2/access_token") {
			w.Write([]byte(`{"access_token":"AT","openid":"O","unionid":"U"}`))
			return
		}
		w.Write([]byte(`{"openid":"O","nickname":"n","unionid":"U"}`))
	})
	ctx := context.Background()
	users := newMemUserStore()
	if err := users.Create(ctx, &User{ID: "user-off", Email: "off@example.com", Name: "Off", Status: StatusDisabled}); err != nil {
		t.Fatalf("seed disabled account: %v", err)
	}
	oauth := &memOAuthStore{rows: []OAuthAccount{{
		ID: "oauth-1", UserID: "user-off", Provider: "wechat", Subject: "U",
	}}}
	svc := oauthService(users, newMemSessionStore(), oauth)
	if _, err := svc.CompleteOAuth(ctx, "wechat", "code", "vrf", "https://cb", "ua", "127.0.0.1"); err != ErrUserDisabled {
		t.Fatalf("err = %v, want ErrUserDisabled", err)
	}
}

func TestCompleteOAuthSessionFailureAbortsTheLogin(t *testing.T) {
	googleWithUserinfo(t, http.StatusOK, `{"sub":"S","email":"s@example.com","name":"S"}`)
	sessions := &errSessionStore{memSessionStore: newMemSessionStore(), createErr: errStoreDown}
	svc := oauthService(newMemUserStore(), sessions, &memOAuthStore{})
	if _, err := svc.CompleteOAuth(context.Background(), "google", "code", "vrf", "https://cb", "ua", "127.0.0.1"); !errors.Is(err, errStoreDown) {
		t.Fatalf("err = %v, want %v", err, errStoreDown)
	}
}
