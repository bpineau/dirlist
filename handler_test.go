package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func setupFixture(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()

	writeFile := func(rel, content string, mtime time.Time) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(full, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	t1 := time.Date(2025, 1, 10, 8, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 6, 15, 14, 30, 0, 0, time.UTC)
	t3 := time.Date(2026, 10, 3, 18, 19, 0, 0, time.UTC)

	writeFile("beta.txt", "short", t2)
	writeFile("alpha.bin", strings.Repeat("a", 2048), t1)
	writeFile("index.html", "<script>alert(1)</script><p>hello</p>", t3)
	writeFile(".hidden", "secret", t3)
	writeFile(".git/config", "[core]", t3)
	writeFile("sub/nested.txt", "nested content", t2)
	writeFile("sub/.dotfile", "hidden nested", t2)
	writeFile("sub/deep/leaf.txt", "leaf", t1)
	writeFile("my dir/with spaces.txt", "spaced", t2)
	if err := os.Chtimes(filepath.Join(dir, "my dir"), t1, t1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "sub"), t3, t3); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return &handler{root: root}, dir
}

func assertCommonHeaders(t *testing.T, h http.Header) {
	t.Helper()
	if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := h.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := h.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := h.Get("Content-Security-Policy"); got == "" {
		t.Errorf("missing Content-Security-Policy header")
	}
}

func TestMethods(t *testing.T) {
	h, _ := setupFixture(t)

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
		req := httptest.NewRequest(method, "/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s / = %d, want 405", method, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s Allow = %q, want GET, HEAD", method, got)
		}
		assertCommonHeaders(t, rec.Header())
	}

	// Non-empty body on GET is rejected with 400.
	bodyReq := httptest.NewRequest(http.MethodGet, "/", strings.NewReader("unexpected"))
	bodyRec := httptest.NewRecorder()
	h.ServeHTTP(bodyRec, bodyReq)
	if bodyRec.Code != http.StatusBadRequest {
		t.Errorf("GET with body = %d, want 400", bodyRec.Code)
	}
	assertCommonHeaders(t, bodyRec.Header())

	// HEAD on listing returns exact Content-Length and empty body.
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/", nil))
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "/", nil))
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD / = %d, want 200", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD / body length = %d, want 0", headRec.Body.Len())
	}
	if got, want := headRec.Header().Get("Content-Length"), strconv.Itoa(getRec.Body.Len()); got != want {
		t.Errorf("HEAD Content-Length = %q, want %q", got, want)
	}

	// HEAD on regular file.
	headFile := httptest.NewRecorder()
	h.ServeHTTP(headFile, httptest.NewRequest(http.MethodHead, "/beta.txt", nil))
	if headFile.Code != http.StatusOK || headFile.Body.Len() != 0 || headFile.Header().Get("Content-Length") != "5" {
		t.Errorf("HEAD /beta.txt = %d len=%d cl=%q", headFile.Code, headFile.Body.Len(), headFile.Header().Get("Content-Length"))
	}
}

func TestRootListingAndNoIndexHijack(t *testing.T) {
	h, _ := setupFixture(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	assertCommonHeaders(t, rec.Header())
	if got := rec.Header().Get("Content-Security-Policy"); got != dirCSP {
		t.Errorf("CSP = %q, want %q", got, dirCSP)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control = %q, want no-cache", got)
	}

	body := rec.Body.String()
	// Must list index.html instead of serving it.
	if !strings.Contains(body, `href="./index.html"`) {
		t.Errorf("listing should include index.html, got:\n%s", body)
	}
	// Must have zero JS and zero parent link at root.
	if strings.Contains(body, "<script") {
		t.Errorf("listing must not contain script tags")
	}
	if strings.Contains(body, `href="../"`) {
		t.Errorf("root listing must not contain parent link")
	}
	// Hidden files and directories must be excluded.
	if strings.Contains(body, ".hidden") || strings.Contains(body, ".git") {
		t.Errorf("listing leaked hidden entries:\n%s", body)
	}
	// Directories must appear before files, formatted cleanly.
	idxMyDir := strings.Index(body, `href="./my%20dir/"`)
	idxSub := strings.Index(body, `href="./sub/"`)
	idxAlpha := strings.Index(body, `href="./alpha.bin"`)
	idxBeta := strings.Index(body, `href="./beta.txt"`)
	if idxMyDir < 0 || idxSub < 0 || idxAlpha < 0 || idxBeta < 0 {
		t.Fatalf("missing expected entries in listing:\n%s", body)
	}
	if idxMyDir >= idxSub || idxSub >= idxAlpha || idxAlpha >= idxBeta {
		t.Errorf("unexpected default order: myDir=%d sub=%d alpha=%d beta=%d", idxMyDir, idxSub, idxAlpha, idxBeta)
	}
	if !strings.Contains(body, "2.0 KiB") || !strings.Contains(body, "5 B") {
		t.Errorf("expected formatted file sizes in listing:\n%s", body)
	}
	if !strings.Contains(body, "2026-10-03 18:19 UTC") {
		t.Errorf("expected UTC modification timestamp in listing:\n%s", body)
	}
}

func TestSubdirectoriesAndRedirects(t *testing.T) {
	h, _ := setupFixture(t)

	// Directory without trailing slash redirects cleanly.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/my%20dir", nil))
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/my%20dir/" {
		t.Fatalf("GET /my%%20dir = %d Location=%q", rec.Code, rec.Header().Get("Location"))
	}
	assertCommonHeaders(t, rec.Header())

	// Subdirectory listing shows parent link and breadcrumbs, hides dotfiles.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sub/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sub/ = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="../"`) {
		t.Errorf("subdirectory should include ../ link")
	}
	if !strings.Contains(body, `<h1>Index of /sub/</h1>`) {
		t.Errorf("missing subdirectory heading in:\n%s", body)
	}
	if !strings.Contains(body, `href="./deep/"`) || !strings.Contains(body, `href="./nested.txt"`) {
		t.Errorf("missing nested entries in:\n%s", body)
	}
	if strings.Contains(body, ".dotfile") {
		t.Errorf("subdirectory leaked .dotfile")
	}

	// Trailing slash on regular file returns 404.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/beta.txt/", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /beta.txt/ = %d, want 404", rec.Code)
	}
}

func TestFileDownloadRangeAndHeaders(t *testing.T) {
	h, _ := setupFixture(t)

	// Normal file download.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/index.html", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /index.html = %d, want 200", rec.Code)
	}
	assertCommonHeaders(t, rec.Header())
	if got := rec.Header().Get("Content-Security-Policy"); got != fileCSP {
		t.Errorf("file CSP = %q, want %q", got, fileCSP)
	}
	if !strings.Contains(rec.Body.String(), "<p>hello</p>") {
		t.Errorf("unexpected file content: %q", rec.Body.String())
	}

	// Range request.
	req := httptest.NewRequest(http.MethodGet, "/sub/nested.txt", nil)
	req.Header.Set("Range", "bytes=0-5")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "nested" {
		t.Errorf("Range request = %d %q, want 206 'nested'", rec.Code, rec.Body.String())
	}

	// If-Modified-Since returns 304.
	req = httptest.NewRequest(http.MethodGet, "/beta.txt", nil)
	req.Header.Set("If-Modified-Since", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since = %d, want 304", rec.Code)
	}
	assertCommonHeaders(t, rec.Header())
}

func TestSecurityTraversalHiddenAndMalformedPaths(t *testing.T) {
	h, _ := setupFixture(t)

	paths := []string{
		"/.hidden",
		"/.git",
		"/.git/",
		"/.git/config",
		"/sub/.dotfile",
		"/..",
		"/../",
		"/../etc/passwd",
		"/sub/../beta.txt",
		"/sub/../../etc/passwd",
		"/./beta.txt",
		"/%2e%2e/beta.txt",
		"/%2ehidden",
		"//",
		"//evil.com/",
		"/sub//nested.txt",
		`/sub\nested.txt`,
		"/beta%00.txt",
		"/nonexistent",
	}

	for _, p := range paths {
		req := &http.Request{
			Method: http.MethodGet,
			URL:    &url.URL{Path: p},
		}
		if decoded, err := url.PathUnescape(p); err == nil {
			req.URL.Path = decoded
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %q (decoded %q) = %d, want 404", p, req.URL.Path, rec.Code)
		}
		assertCommonHeaders(t, rec.Header())
	}

	// Non-leading-slash path.
	req := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "beta.txt"}}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET relative path = %d, want 404", rec.Code)
	}
}

func TestSymlinksAndFIFORejected(t *testing.T) {
	h, dir := setupFixture(t)
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("outside secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outsideFile, filepath.Join(dir, "escape-file.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(dir, "escape-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "beta.txt"), filepath.Join(dir, "internal-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "sub"), filepath.Join(dir, "sub-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, ".hidden"), filepath.Join(dir, "hidden-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	// None of the symlinks or FIFO appear in the listing.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	for _, forbidden := range []string{"escape-file.txt", "escape-dir", "internal-link.txt", "sub-link", "hidden-link.txt", "pipe"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("listing should not contain %q:\n%s", forbidden, body)
		}
	}

	// Requesting any of them returns 404 and does not block.
	for _, p := range []string{
		"/escape-file.txt",
		"/escape-dir/",
		"/escape-dir/outside.txt",
		"/internal-link.txt",
		"/sub-link/",
		"/sub-link/nested.txt",
		"/hidden-link.txt",
		"/pipe",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", p, rec.Code)
		}
	}
}

func TestSorting(t *testing.T) {
	h, _ := setupFixture(t)

	cases := []struct {
		query  string
		order  []string
		marker string
	}{
		{"", []string{"my dir", "sub", "alpha.bin", "beta.txt", "index.html"}, "Name ^"},
		{"?sort=name", []string{"my dir", "sub", "alpha.bin", "beta.txt", "index.html"}, "Name ^"},
		{"?sort=-name", []string{"sub", "my dir", "index.html", "beta.txt", "alpha.bin"}, "Name v"},
		{"?sort=size", []string{"my dir", "sub", "beta.txt", "index.html", "alpha.bin"}, "Size ^"},
		{"?sort=-size", []string{"my dir", "sub", "alpha.bin", "index.html", "beta.txt"}, "Size v"},
		{"?sort=time", []string{"my dir", "sub", "alpha.bin", "beta.txt", "index.html"}, "Modified ^"},
		{"?sort=-time", []string{"sub", "my dir", "index.html", "beta.txt", "alpha.bin"}, "Modified v"},
		{"?sort=<script>xss</script>", []string{"my dir", "sub", "alpha.bin", "beta.txt", "index.html"}, "Name ^"},
	}

	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+tc.query, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.marker) {
				t.Errorf("missing marker %q in:\n%s", tc.marker, body)
			}
			if strings.Contains(body, "xss") {
				t.Errorf("unsanitized query reflected in HTML")
			}
			// Check entry order inside <tbody>.
			_, tbody, ok := strings.Cut(body, "<tbody>")
			if !ok {
				t.Fatalf("missing <tbody> in:\n%s", body)
			}
			prev := -1
			for _, name := range tc.order {
				idx := strings.Index(tbody, ">"+name)
				if idx < 0 {
					t.Fatalf("missing %q in tbody:\n%s", name, tbody)
				}
				if idx <= prev {
					t.Errorf("order mismatch for %q: %q at %d after %d", tc.query, name, idx, prev)
				}
				prev = idx
			}
		})
	}
}

func TestSortCaseTieBreaker(t *testing.T) {
	entries := []entry{
		{name: "foo.txt"},
		{name: "Foo.txt"},
	}
	sortEntries(entries, "name")
	if entries[0].name != "Foo.txt" || entries[1].name != "foo.txt" {
		t.Fatalf("unexpected tie-break order: %+v", entries)
	}
}

func TestSpecialFilenamesEscapedAndDownloadable(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		`a<b>c & "d".txt`,
		`javascript:alert(1).txt`,
		`a#b?c%d.txt`,
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("payload:"+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h := &handler{root: root}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if strings.Contains(body, "<b>") || strings.Contains(body, "ZgotmplZ") {
		t.Fatalf("improper HTML escaping in:\n%s", body)
	}
	if !strings.Contains(body, `href="./javascript:alert%281%29.txt"`) {
		t.Errorf("expected safe ./ prefixed href for colon filename:\n%s", body)
	}

	// Verify each file can be downloaded via its escaped URL through a real HTTP server.
	ts := httptest.NewServer(h)
	defer ts.Close()
	for _, name := range names {
		resp, err := http.Get(ts.URL + "/" + url.PathEscape(name))
		if err != nil {
			t.Fatalf("GET %q failed: %v", name, err)
		}
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || string(got) != "payload:"+name {
			t.Errorf("GET %q = %d %q", name, resp.StatusCode, string(got))
		}
	}
}

func TestAppendSize(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1023, "1023 B"},
		{1024, "1.0 KiB"},
		{162672, "158.9 KiB"},
		{10653787, "10.2 MiB"},
		{2 * 1024 * 1024 * 1024, "2.0 GiB"},
		{3 * 1024 * 1024 * 1024 * 1024, "3.0 TiB"},
	}
	for _, tc := range cases {
		var buf bytes.Buffer
		appendSize(&buf, tc.n)
		if got := buf.String(); got != tc.want {
			t.Errorf("appendSize(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func BenchmarkServeDir100(b *testing.B) {
	dir := b.TempDir()
	for i := range 100 {
		name := fmt.Sprintf("file-%03d.bin", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	h := &handler{root: root}
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d", rec.Code)
		}
	}
}
