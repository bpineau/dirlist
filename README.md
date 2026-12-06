# dirlist

dirlist is a minimal, read-only HTTP/1.1 static directory listing and file
download server designed to run behind a TLS-terminating reverse proxy or
tunnel.

It is written in Go with the standard library only, serves plain HTML without
JavaScript, confines all filesystem access with `os.Root`, ships as a single
static binary `FROM scratch`, and is small enough to be read in full in a few
minutes.

License: MIT.

## Deployment

```yaml
services:
  files:
    image: ghcr.io/bpineau/dirlist:latest
    restart: unless-stopped
    user: "65534:65534"
    read_only: true
    cap_drop: [ALL]
    security_opt:
      - no-new-privileges:true
      - seccomp=./dirlist-seccomp.json   # shipped with each release
    mem_limit: 32m
    pids_limit: 32
    cpus: 1
    environment:
      - GOMAXPROCS=1
      - GOGC=20
      - GOMEMLIMIT=8MiB
    ports:
      - "127.0.0.1:8080:8080"
    command: ["--listen", ":8080", "--root", "/srv"]
    volumes:
      - /path/to/files:/srv:ro
```

The image contains only the static `/dirlist` binary (`FROM scratch`, user
`65534:65534`). It needs no writable path, no `/tmp`, no capability, no child
process, and no outbound network access.

## Usage

```sh
dirlist --listen 127.0.0.1:8080 --root /srv
```

Each flag can also be set through an environment variable (`DIRLIST_LISTEN`,
`DIRLIST_ROOT`); the command line wins.

| Flag | Default | Purpose |
| --- | --- | --- |
| `--listen` | `:8080` | TCP listen address |
| `--root` | `.` | Root directory to serve |

`SIGTERM` and `SIGINT` trigger a graceful shutdown with a 10-second drain
window.

## Behaviour

- **Always lists directories.** Visiting `/` or `/sub/` renders a minimalist
  HTML table (name, size, UTC modification time). `index.html` is never served
  automatically in place of a directory listing.
- **Sorting without JavaScript.** Column headers link to `?sort=name`,
  `?sort=size`, and `?sort=time` (prefix `-` for descending). Directories
  always appear before files. Unknown values fall back to ascending name.
- **Subdirectories.** Browsing into subdirectories is supported; a `../` link
  is shown inside subdirectories, never at `/`. Directory URLs without a
  trailing slash redirect (`301`) to their trailing-slash form.
- **Downloads.** Files are served via Go's `http.ServeContent` (`GET`, `HEAD`,
  `Range`, `If-Modified-Since`, and zero-copy `sendfile` on Linux).

## Security model

dirlist assumes a TLS-terminating proxy or tunnel in front of it and speaks
plain HTTP/1.1 only (`ReadHeaderTimeout` 10s, `ReadTimeout` 15s, `IdleTimeout`
60s, `MaxHeaderBytes` 8 KiB).

- **Methods and bodies.** Only `GET` and `HEAD` are accepted (`405` otherwise);
  requests with a non-empty body receive `400`.
- **Root confinement.** All filesystem access goes through Go's `os.Root`.
  Path segments starting with `.` (including `.`, `..`, and dotfiles), empty
  segments, backslashes, and control characters are rejected with `404`.
- **Hidden files and symlinks.** Dotfiles, dot-directories, symlinks, and
  non-regular special files (FIFOs, sockets, devices) are excluded from
  listings and rejected with `404` if requested directly (`Lstat` +
  `O_NOFOLLOW|O_NONBLOCK`).
- **Defensive headers.** Every response carries `X-Content-Type-Options:
  nosniff`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`, and a
  strict `Content-Security-Policy` that blocks scripts on both listings and
  served files.
- **Seccomp.** `dirlist-seccomp.json` allows only the syscalls dirlist and runc
  need, forbids `connect` (no outbound network), restricts `socket` to TCP
  IPv4/IPv6 streams only, forbids file creation/truncation flags on `openat`,
  and returns `EPERM` for everything else.

## Auditing

`go.mod` has no `require` block. The entire server lives in two files:

1. `main.go` (flags, environment variables, HTTP/1.1 server timeouts, graceful
   shutdown)
2. `handler.go` (path validation, `os.Root` access, directory listing, sorting,
   defensive headers)

## Verifying a release

Releases are built by GitHub Actions using the latest stable Go release. Before
an image is tagged, CI lints and scans the code, runs race tests and a confined
Docker integration test under `dirlist-seccomp.json` on native `amd64` and
`arm64`, and verifies bit-for-bit reproducibility. The release job pushes by
digest, checks both binaries against the tested ones, attests the digest, and
only then moves the version and `latest` tags.

## Development

```sh
make tools         # once: install golangci-lint and govulncheck
make check         # gofmt, go vet, nodeps, golangci-lint, govulncheck, race tests
make cover         # coverage report
make integration   # on Linux with Docker and strace
make build         # static binary (CGO_ENABLED=0)
```
