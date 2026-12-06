// Command dirlist is a minimal, read-only HTTP/1.1 directory listing and
// file download server. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

type options struct {
	listen string
	root   string
}

func envOr(getenv func(string) (string, bool), key, fallback string) string {
	if v, ok := getenv(key); ok {
		return v
	}
	return fallback
}

func parse(args []string, getenv func(string) (string, bool), out io.Writer) (options, error) {
	var o options
	f := flag.NewFlagSet("dirlist", flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&o.listen, "listen", envOr(getenv, "DIRLIST_LISTEN", ":8080"), "TCP listen address")
	f.StringVar(&o.root, "root", envOr(getenv, "DIRLIST_ROOT", "."), "root directory to serve")
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if f.NArg() != 0 {
		return o, errors.New("unexpected positional arguments")
	}
	if strings.TrimSpace(o.listen) == "" || strings.TrimSpace(o.root) == "" {
		return o, errors.New("listen address and root directory must not be empty")
	}
	return o, nil
}

func serve(ctx context.Context, h http.Handler, ln net.Listener) error {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    8 << 10,
		Protocols:         protocols,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		shutErr := srv.Shutdown(shutCtx)
		serveErr := <-errCh
		if shutErr != nil {
			return shutErr
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			return serveErr
		}
		return nil
	}
}

func main() { os.Exit(run(os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr)) }

func run(args []string, getenv func(string) (string, bool), stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return runContext(ctx, args, getenv, stdout, stderr)
}

func runContext(ctx context.Context, args []string, getenv func(string) (string, bool), stdout, stderr io.Writer) int {
	logger := log.New(stdout, "", log.LstdFlags|log.LUTC)
	o, err := parse(args, getenv, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		logger.Printf("error: %v", err)
		return 2
	}

	root, err := os.OpenRoot(o.root)
	if err != nil {
		logger.Printf("error: %v", err)
		return 2
	}
	defer root.Close()

	ln, err := net.Listen("tcp", o.listen)
	if err != nil {
		logger.Printf("error: %v", err)
		return 2
	}
	defer func() { _ = ln.Close() }()

	logger.Printf("start version=%s listen=%s root=%s", version, ln.Addr().String(), o.root)
	if err := serve(ctx, &handler{root: root}, ln); err != nil {
		logger.Printf("error: %v", err)
		return 1
	}
	logger.Print("stop")
	return 0
}
