package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestPublicDownloadNoListing(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha"), 0o644)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>root</html>"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("beta"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "index.html"), []byte("<html>site</html>"), 0o644)
	outside := filepath.Join(filepath.Dir(dir), "outside.txt")
	os.WriteFile(outside, []byte("secret"), 0o600)
	h := http.StripPrefix("/dl/", PublicDownloadNoListing(dir))

	cases := []struct {
		path   string
		status int
		body   string
	}{
		{"/dl/", 404, ""},
		{"/dl/sub", 404, ""},
		{"/dl/sub/", 404, ""},
		{"/dl/a.txt", 200, "alpha"},
		{"/dl/sub/b.txt", 200, "beta"},
		{"/dl/index.html", 200, "<html>root</html>"},
		{"/dl/sub/index.html", 200, "<html>site</html>"},
		{"/dl/missing.txt", 404, ""},
		{"/dl/../missing.txt", 404, ""},
		{"/dl/../outside.txt", 404, ""},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", tc.path, w.Code, tc.status)
		}
		if tc.body != "" && w.Body.String() != tc.body {
			t.Errorf("%s: body = %q, want %q", tc.path, w.Body.String(), tc.body)
		}
	}
}
