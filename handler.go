package main

import (
	"bytes"
	"cmp"
	"fmt"
	"html/template"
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
)

type entry struct {
	Name    string
	Href    string
	SizeStr string
	ModStr  string
	IsDir   bool
	Size    int64
	ModTime time.Time
}

type crumb struct {
	Label string
	Href  string
}

type pageData struct {
	Title     string
	Crumbs    []crumb
	HasParent bool
	Entries   []entry
	NameHref  string
	SizeHref  string
	TimeHref  string
	NameMark  string
	SizeMark  string
	TimeMark  string
}

var listingTmpl = template.Must(template.New("listing").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Index of {{.Title}}</title>
<style>
body { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; max-width: 60rem; margin: 1.5rem auto; padding: 0 1rem; line-height: 1.5; }
h1 { font-size: 1.1rem; font-weight: 600; margin: 0 0 1rem; word-break: break-all; }
table { width: 100%; border-collapse: collapse; }
th, td { text-align: left; padding: 0.25rem 0.5rem; white-space: nowrap; }
th { border-bottom: 1px solid #ccc; }
td:first-child { width: 100%; white-space: normal; word-break: break-all; }
th.num, td.num { text-align: right; }
a { text-decoration: none; }
a:hover { text-decoration: underline; }
tbody tr:hover { background: rgba(128, 128, 128, 0.12); }
@media (max-width: 40rem) { .mtime { display: none; } }
</style>
</head>
<body>
<h1>Index of {{range .Crumbs}}<a href="{{.Href}}">{{.Label}}</a>{{end}}</h1>
<table>
<thead>
<tr>
<th><a href="{{.NameHref}}">Name{{.NameMark}}</a></th>
<th class="num"><a href="{{.SizeHref}}">Size{{.SizeMark}}</a></th>
<th class="mtime"><a href="{{.TimeHref}}">Modified{{.TimeMark}}</a></th>
</tr>
</thead>
<tbody>
{{if .HasParent}}<tr><td><a href="../">../</a></td><td class="num">-</td><td class="mtime">-</td></tr>
{{end}}{{range .Entries}}<tr><td><a href="{{.Href}}">{{.Name}}{{if .IsDir}}/{{end}}</a></td><td class="num">{{.SizeStr}}</td><td class="mtime">{{.ModStr}}</td></tr>
{{end}}</tbody>
</table>
</body>
</html>
`))

type handler struct {
	root *os.Root
}

func newHandler(root *os.Root) http.Handler {
	return &handler{root: root}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setCommonHeaders(w.Header())

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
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

	w.Header().Set("Content-Security-Policy", fileCSP)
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
		href := "./" + url.PathEscape(name)
		sizeStr := "-"
		var size int64
		if isDir {
			href += "/"
		} else {
			size = info.Size()
			sizeStr = formatSize(size)
		}
		mod := info.ModTime().UTC()
		entries = append(entries, entry{
			Name:    name,
			Href:    href,
			SizeStr: sizeStr,
			ModStr:  mod.Format("2006-01-02 15:04 UTC"),
			IsDir:   isDir,
			Size:    size,
			ModTime: mod,
		})
	}

	sortKey := normalizeSort(r.URL.Query().Get("sort"))
	sortEntries(entries, sortKey)

	data := buildPageData(rel, entries, sortKey)
	var buf bytes.Buffer
	if err := listingTmpl.Execute(&buf, data); err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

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

func setCommonHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
}

// cleanRelPath validates a URL path and returns a clean relative path suitable
// for os.Root. It rejects traversal segments, hidden segments, empty segments,
// backslashes, and control characters.
func cleanRelPath(urlPath string) (string, bool, bool) {
	if !strings.HasPrefix(urlPath, "/") {
		return "", false, false
	}
	for i := range len(urlPath) {
		b := urlPath[i]
		if b == '\\' || b < 0x20 || b == 0x7f {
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
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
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
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		var c int
		switch field {
		case "size":
			c = cmp.Compare(a.Size, b.Size)
		case "time":
			c = a.ModTime.Compare(b.ModTime)
		}
		if desc {
			c = -c
		}
		if c == 0 {
			c = strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
			if c == 0 {
				c = strings.Compare(a.Name, b.Name)
			}
			if field == "name" && desc {
				c = -c
			}
		}
		return c
	})
}

func buildPageData(rel string, entries []entry, sortKey string) pageData {
	title := "/"
	crumbs := []crumb{{Label: "/", Href: "/"}}
	if rel != "." {
		title = "/" + rel + "/"
		parts := strings.Split(rel, "/")
		var acc strings.Builder
		acc.WriteByte('/')
		for _, p := range parts {
			acc.WriteString(url.PathEscape(p))
			acc.WriteByte('/')
			crumbs = append(crumbs, crumb{Label: p + "/", Href: acc.String()})
		}
	}

	next := func(col string) (string, string) {
		switch sortKey {
		case col:
			return "?sort=-" + col, " ^"
		case "-" + col:
			return "?sort=" + col, " v"
		default:
			return "?sort=" + col, ""
		}
	}
	nameHref, nameMark := next("name")
	sizeHref, sizeMark := next("size")
	timeHref, timeMark := next("time")

	return pageData{
		Title:     title,
		Crumbs:    crumbs,
		HasParent: rel != ".",
		Entries:   entries,
		NameHref:  nameHref,
		SizeHref:  sizeHref,
		TimeHref:  timeHref,
		NameMark:  nameMark,
		SizeMark:  sizeMark,
		TimeMark:  timeMark,
	}
}

func formatSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 3; v /= unit {
		div *= unit
		exp++
	}
	suffixes := [4]string{"KiB", "MiB", "GiB", "TiB"}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), suffixes[exp])
}
