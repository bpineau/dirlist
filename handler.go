package main

import (
	"bytes"
	"cmp"
	"html"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	dirCSP  = "default-src 'none'; style-src 'unsafe-inline'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'"
	fileCSP = "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'"

	pageCSS = `body{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;max-width:60rem;margin:1.5rem auto;padding:0 1rem;line-height:1.5}` +
		`h1{font-size:1.1rem;font-weight:600;margin:0 0 1rem;word-break:break-all}` +
		`table{width:100%;border-collapse:collapse}` +
		`th,td{text-align:left;padding:.25rem .5rem;white-space:nowrap}` +
		`th{border-bottom:1px solid #ccc}` +
		`td:first-child{width:100%;white-space:normal;word-break:break-all}` +
		`th.n,td.n{text-align:right}` +
		`a{text-decoration:none}a:hover{text-decoration:underline}` +
		`tbody tr:hover{background:rgba(128,128,128,.12)}` +
		`@media(max-width:40rem){.m{display:none}}`
)

type entry struct {
	name    string
	isDir   bool
	size    int64
	modTime time.Time
}

type handler struct {
	root *os.Root
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("Content-Security-Policy", "default-src 'none'")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("X-Frame-Options", "DENY")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hdr.Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength > 0 {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}

	rel, trailingSlash, ok := cleanRelPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}

	f, info, err := openSafe(h.root, rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	if info.IsDir() {
		if !trailingSlash {
			http.Redirect(w, r, "/"+escapeRelPath(rel)+"/", http.StatusMovedPermanently)
			return
		}
		h.serveDir(w, r, f, rel)
		return
	}
	if trailingSlash {
		http.NotFound(w, r)
		return
	}

	hdr.Set("Content-Security-Policy", fileCSP)
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (h *handler) serveDir(w http.ResponseWriter, r *http.Request, f *os.File, rel string) {
	dirEntries, err := f.ReadDir(-1)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	entries := make([]entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if strings.HasPrefix(name, ".") || de.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		isDir := info.IsDir()
		if !isDir && !info.Mode().IsRegular() {
			continue
		}
		var size int64
		if !isDir {
			size = info.Size()
		}
		entries = append(entries, entry{
			name:    name,
			isDir:   isDir,
			size:    size,
			modTime: info.ModTime().UTC(),
		})
	}

	sortKey := normalizeSort(r.URL.Query().Get("sort"))
	sortEntries(entries, sortKey)

	var buf bytes.Buffer
	renderListing(&buf, rel, entries, sortKey)

	hdr := w.Header()
	hdr.Set("Content-Security-Policy", dirCSP)
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(buf.Bytes())
	}
}

func renderListing(buf *bytes.Buffer, rel string, entries []entry, sortKey string) {
	title := "/"
	if rel != "." {
		title = "/" + rel + "/"
	}
	escTitle := html.EscapeString(title)

	buf.Grow(900 + len(entries)*120)
	buf.WriteString(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<meta name="color-scheme" content="light dark"><title>Index of `)
	buf.WriteString(escTitle)
	buf.WriteString(`</title><style>`)
	buf.WriteString(pageCSS)
	buf.WriteString(`</style></head><body><h1>Index of `)
	buf.WriteString(escTitle)
	buf.WriteString(`</h1><table><thead><tr>`)
	writeSortHeader(buf, "name", "Name", "", sortKey)
	writeSortHeader(buf, "size", "Size", "n", sortKey)
	writeSortHeader(buf, "time", "Modified", "m", sortKey)
	buf.WriteString(`</tr></thead><tbody>`)

	if rel != "." {
		buf.WriteString(`<tr><td><a href="../">../</a></td><td class="n">-</td><td class="m">-</td></tr>`)
	}
	var timeBuf [24]byte
	for _, e := range entries {
		buf.WriteString(`<tr><td><a href="./`)
		buf.WriteString(url.PathEscape(e.name))
		if e.isDir {
			buf.WriteByte('/')
		}
		buf.WriteString(`">`)
		buf.WriteString(html.EscapeString(e.name))
		if e.isDir {
			buf.WriteByte('/')
		}
		buf.WriteString(`</a></td><td class="n">`)
		if e.isDir {
			buf.WriteByte('-')
		} else {
			appendSize(buf, e.size)
		}
		buf.WriteString(`</td><td class="m">`)
		buf.Write(e.modTime.AppendFormat(timeBuf[:0], "2006-01-02 15:04 UTC"))
		buf.WriteString(`</td></tr>`)
	}
	buf.WriteString(`</tbody></table></body></html>`)
}

func writeSortHeader(buf *bytes.Buffer, col, label, class, sortKey string) {
	href, mark := "?sort="+col, ""
	switch sortKey {
	case col:
		href, mark = "?sort=-"+col, " ^"
	case "-" + col:
		mark = " v"
	}
	buf.WriteString("<th")
	if class != "" {
		buf.WriteString(` class="`)
		buf.WriteString(class)
		buf.WriteByte('"')
	}
	buf.WriteString(`><a href="`)
	buf.WriteString(href)
	buf.WriteString(`">`)
	buf.WriteString(label)
	buf.WriteString(mark)
	buf.WriteString("</a></th>")
}

// cleanRelPath validates a URL path and returns a clean relative path for
// os.Root. It rejects traversal segments, hidden segments, empty segments,
// backslashes, and control characters.
func cleanRelPath(urlPath string) (string, bool, bool) {
	if !strings.HasPrefix(urlPath, "/") {
		return "", false, false
	}
	for i := range len(urlPath) {
		if b := urlPath[i]; b == '\\' || b < 0x20 || b == 0x7f {
			return "", false, false
		}
	}
	if urlPath == "/" {
		return ".", true, true
	}

	trailingSlash := strings.HasSuffix(urlPath, "/")
	trimmed := strings.TrimSuffix(strings.TrimPrefix(urlPath, "/"), "/")
	if trimmed == "" {
		return "", false, false
	}
	for seg := range strings.SplitSeq(trimmed, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return "", false, false
		}
	}
	return trimmed, trailingSlash, true
}

// openSafe opens rel inside root without following any symlink along the path
// and rejects non-regular, non-directory entries such as FIFOs or devices.
func openSafe(root *os.Root, rel string) (*os.File, os.FileInfo, error) {
	if rel != "." {
		parts := strings.Split(rel, "/")
		for i := range parts {
			fi, err := root.Lstat(strings.Join(parts[:i+1], "/"))
			if err != nil {
				return nil, nil, err
			}
			if i < len(parts)-1 {
				if !fi.IsDir() {
					return nil, nil, fs.ErrNotExist
				}
			} else if !fi.IsDir() && !fi.Mode().IsRegular() {
				return nil, nil, fs.ErrNotExist
			}
		}
	}

	var (
		f   *os.File
		err error
	)
	if rel == "." {
		f, err = root.Open(".")
	} else {
		f, err = root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	}
	if err != nil {
		return nil, nil, err
	}

	info, err := f.Stat()
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		f.Close()
		return nil, nil, fs.ErrNotExist
	}
	return f, info, nil
}

func escapeRelPath(rel string) string {
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func normalizeSort(raw string) string {
	switch raw {
	case "name", "-name", "size", "-size", "time", "-time":
		return raw
	default:
		return "name"
	}
}

func sortEntries(entries []entry, key string) {
	desc := strings.HasPrefix(key, "-")
	field := strings.TrimPrefix(key, "-")
	slices.SortFunc(entries, func(a, b entry) int {
		if a.isDir != b.isDir {
			if a.isDir {
				return -1
			}
			return 1
		}
		var c int
		switch field {
		case "size":
			c = cmp.Compare(a.size, b.size)
		case "time":
			c = a.modTime.Compare(b.modTime)
		}
		if desc {
			c = -c
		}
		if c == 0 {
			c = strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
			if c == 0 {
				c = strings.Compare(a.name, b.name)
			}
			if field == "name" && desc {
				c = -c
			}
		}
		return c
	})
}

func appendSize(buf *bytes.Buffer, n int64) {
	const unit = 1024
	var tmp [24]byte
	if n < unit {
		buf.Write(strconv.AppendInt(tmp[:0], n, 10))
		buf.WriteString(" B")
		return
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 3; v /= unit {
		div *= unit
		exp++
	}
	suffixes := [4]string{" KiB", " MiB", " GiB", " TiB"}
	buf.Write(strconv.AppendFloat(tmp[:0], float64(n)/float64(div), 'f', 1, 64))
	buf.WriteString(suffixes[exp])
}
