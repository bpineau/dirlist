// Command dirlist is a minimal, read-only HTTP/1.1 directory listing and
// file download server. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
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

const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 15 * time.Second
	idleTimeout       = 60 * time.Second
	shutdownTimeout   = 10 * time.Second
	maxHeaderBytes    = 8 << 10
)

type options struct {
	listen string
	root   string
}

// parse reads the flags in args and, for each flag not given there, the
// DIRLIST_* environment variable of the same name.
func parse(args []string, getenv func(string) (string, bool), out io.Writer) (options, error) {
	var o options
	f := flag.NewFlagSet("dirlist", flag.ContinueOnError)
	f.SetOutput(out)
	f.StringVar(&o.listen, "listen", ":8080", "TCP listen address")
	f.StringVar(&o.root, "root", ".", "root directory to serve")
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if f.NArg() != 0 {
		return o, errors.New("unexpected positional arguments")
	}
	if err := fromEnvironment(f, getenv); err != nil {
		return o, err
	}
	if strings.TrimSpace(o.listen) == "" {
		return o, errors.New("listen address must not be empty")
	}
	if strings.TrimSpace(o.root) == "" {
		return o, errors.New("root directory must not be empty")
	}
	return o, nil
}

// fromEnvironment sets every flag not given on the command line from its
// DIRLIST_* variable: --listen reads DIRLIST_LISTEN.
func fromEnvironment(f *flag.FlagSet, getenv func(string) (string, bool)) error {
	given := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	var err error
	f.VisitAll(func(fl *flag.Flag) {
		key := "DIRLIST_" + strings.ToUpper(strings.ReplaceAll(fl.Name, "-", "_"))
		value, ok := getenv(key)
		if given[fl.Name] || !ok || err != nil {
			return
		}
		if f.Set(fl.Name, value) != nil {
			err = fmt.Errorf("invalid %s", key)
		}
	})
	return err
}

func newServer(addr string, h http.Handler) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		Protocols:         protocols,
	}
}

func serve(ctx context.Context, srv *http.Server, ln net.Listener) error {
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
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

// run is dirlist from its arguments to its exit status: 0 after a clean stop,
// 1 on a runtime server error, 2 for a configuration or startup error.
func run(args []string, getenv func(string) (string, bool), stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return runContext(ctx, args, getenv, stdout, stderr)
}

func runContext(ctx context.Context, args []string, getenv func(string) (string, bool), stdout, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stdout, nil))
	o, err := parse(args, getenv, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		log.Error("error", "error", err)
		return 2
	}

	root, err := os.OpenRoot(o.root)
	if err != nil {
		log.Error("error", "error", err)
		return 2
	}
	defer root.Close()

	ln, err := net.Listen("tcp", o.listen)
	if err != nil {
		log.Error("error", "error", err)
		return 2
	}
	defer func() { _ = ln.Close() }()

	srv := newServer(ln.Addr().String(), newHandler(root))
	log.Info("start", "version", version, "listen", ln.Addr().String(), "root", o.root)

	if err := serve(ctx, srv, ln); err != nil {
		log.Error("error", "error", err)
		return 1
	}
	log.Info("stop")
	return 0
}
