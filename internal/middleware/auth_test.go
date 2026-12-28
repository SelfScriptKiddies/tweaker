package middleware

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var testAuth = AuthConfig{Username: "admin", Password: "secret", LoginURL: "/login", SecretCookie: "cookie-secret"}

func noopRender(w http.ResponseWriter, _ string, _ interface{}) { w.WriteHeader(http.StatusOK) }

func loginRequest(password string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader("username=admin&password="+password))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestLoginSetsCookieAttributes(t *testing.T) {
	cases := []struct {
		name   string
		tls    bool
		secure bool
	}{
		{name: "plain http", secure: false},
		{name: "https", tls: true, secure: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := loginRequest("secret")
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			LoginHandler(testAuth, noopRender)(w, r)

			if w.Code != http.StatusSeeOther {
				t.Fatalf("status = %d, want 303", w.Code)
			}
			c := w.Result().Cookies()
			if len(c) != 1 || c[0].Name != "auth_session" {
				t.Fatalf("cookies = %v, want one auth_session", c)
			}
			if c[0].SameSite != http.SameSiteStrictMode {
				t.Errorf("SameSite = %v, want Strict", c[0].SameSite)
			}
			if !c[0].HttpOnly || c[0].Path != "/" {
				t.Errorf("HttpOnly = %v, Path = %q", c[0].HttpOnly, c[0].Path)
			}
			if got := c[0].Secure; got != tc.secure {
				t.Errorf("Secure = %v, want %v", got, tc.secure)
			}
		})
	}
}

func TestLoginRejectsWrongPassword(t *testing.T) {
	w := httptest.NewRecorder()
	LoginHandler(testAuth, noopRender)(w, loginRequest("wrong"))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("a cookie was set for a wrong password")
	}
}

func TestBasicAuthMatches(t *testing.T) {
	cases := []struct {
		user, pass string
		want       bool
	}{
		{"admin", "secret", true},
		{"admin", "wrong", false},
		{"root", "secret", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.SetBasicAuth(tc.user, tc.pass)
		if got := isAuthenticated(r, testAuth); got != tc.want {
			t.Errorf("Basic %s:%s authenticated = %v, want %v", tc.user, tc.pass, got, tc.want)
		}
	}
}

func TestAuthMiddlewarePublicPaths(t *testing.T) {
	for _, p := range []string{"/login", "/static/css/style.css", "/dl/tool.sh"} {
		w := httptest.NewRecorder()
		called := false
		h := AuthMiddleware(testAuth)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		if !called {
			t.Errorf("%s was blocked, want public", p)
		}
	}
}

func TestAuthMiddlewareProtectsAPI(t *testing.T) {
	w := httptest.NewRecorder()
	h := AuthMiddleware(testAuth)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler reached without a login")
	}))
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/files", nil))

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
}
