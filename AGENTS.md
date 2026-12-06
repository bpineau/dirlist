# AGENTS.md - working on dirlist

dirlist is a minimal, read-only HTTP/1.1 static file listing and download
server built to sit behind a TLS-terminating reverse proxy or tunnel. It is
small enough to be audited in full in a few minutes; these rules come before
any feature.

## Non-negotiables

1. **Standard library only.** `go.mod` has no `require` block, ever. No cgo,
   no `unsafe`, no code generation. A feature that needs a module is out.
2. **Simple, readable code, as little as the job needs.** No framework, no
   JavaScript, no option nobody asked for.
3. **Strict confinement to the served root.** Every filesystem access goes
   through `os.Root`. Hidden entries (names starting with `.`), traversal
   segments (`.` and `..`), and symlinks are never listed or served.
4. **Always list directories.** Never auto-serve `index.html` or any other
   default file in place of a directory listing.
5. **Defensive HTTP headers on every response.** No inline script, strict CSP,
   `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`,
   `X-Frame-Options: DENY`.
6. **Least privilege at run time.** Read-only filesystem access, no subprocess,
   HTTP/1.1 only, bounded read and idle timeouts.
7. **No personal or deployment data.** This repository is public: examples and
   fixtures use invented names (`example.com`, `/srv`), never a real host,
   path or account.
8. **English everywhere, plain ASCII punctuation**: no typographic dashes or
   curly quotes in code, docs or commits.

## Gate

```sh
make tools    # once: the pinned golangci-lint and govulncheck, into GOBIN
make check    # gofmt, go vet, no dependency, golangci-lint, govulncheck, race tests
make cover    # coverage per package and in total
```

Every branch has a test, error paths included.
