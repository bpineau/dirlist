package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func noEnv(string) (string, bool) { return "", false }

func mapEnv(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestParse(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		var out bytes.Buffer
		o, err := parse(nil, noEnv, &out)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if o.listen != ":8080" || o.root != "." {
			t.Fatalf("got %+v, want :8080 and .", o)
		}
	})

	t.Run("flags", func(t *testing.T) {
		var out bytes.Buffer
		o, err := parse([]string{"--listen", "127.0.0.1:34600", "--root", "/srv"}, noEnv, &out)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if o.listen != "127.0.0.1:34600" || o.root != "/srv" {
			t.Fatalf("got %+v", o)
		}
	})

	t.Run("env and cli precedence", func(t *testing.T) {
		var out bytes.Buffer
		env := mapEnv(map[string]string{
			"DIRLIST_LISTEN": ":9000",
			"DIRLIST_ROOT":   "/data",
		})
		o, err := parse([]string{"--listen", ":34600"}, env, &out)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if o.listen != ":34600" || o.root != "/data" {
			t.Fatalf("got %+v", o)
		}
	})

	t.Run("help", func(t *testing.T) {
		var out bytes.Buffer
		_, err := parse([]string{"--help"}, noEnv, &out)
		if !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("got %v, want flag.ErrHelp", err)
		}
	})

	t.Run("errors", func(t *testing.T) {
		cases := []struct {
			name string
			args []string
			env  func(string) (string, bool)
		}{
			{"unknown flag", []string{"--nope"}, noEnv},
			{"positional arg", []string{"extra"}, noEnv},
			{"empty listen", []string{"--listen", "   "}, noEnv},
			{"empty root", []string{"--root", ""}, noEnv},
			{"empty listen via env", nil, mapEnv(map[string]string{"DIRLIST_LISTEN": ""})},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var out bytes.Buffer
				if _, err := parse(tc.args, tc.env, &out); err == nil {
					t.Fatalf("expected error for %s", tc.name)
				}
			})
		}
	})
}

func TestFromEnvironmentSetError(t *testing.T) {
	f := flag.NewFlagSet("test", flag.ContinueOnError)
	f.Int("port", 8080, "port")
	err := fromEnvironment(f, mapEnv(map[string]string{"DIRLIST_PORT": "notanint"}))
	if err == nil || !strings.Contains(err.Error(), "DIRLIST_PORT") {
		t.Fatalf("got %v, want invalid DIRLIST_PORT", err)
	}
}

func TestRunContextErrors(t *testing.T) {
	t.Run("help exits 0", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runContext(context.Background(), []string{"--help"}, noEnv, &stdout, &stderr)
		if code != 0 {
			t.Fatalf("got %d, want 0", code)
		}
	})

	t.Run("bad flag exits 2", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runContext(context.Background(), []string{"--bad"}, noEnv, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("got %d, want 2", code)
		}
	})

	t.Run("missing root exits 2", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		code := runContext(context.Background(), []string{"--root", missing, "--listen", "127.0.0.1:0"}, noEnv, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("got %d, want 2", code)
		}
	})

	t.Run("root is regular file exits 2", func(t *testing.T) {
		dir := t.TempDir()
		file := filepath.Join(dir, "file.txt")
		if err := os.WriteFile(file, []byte("hi"), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := runContext(context.Background(), []string{"--root", file, "--listen", "127.0.0.1:0"}, noEnv, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("got %d, want 2", code)
		}
	})

	t.Run("invalid listen exits 2", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runContext(context.Background(), []string{"--root", t.TempDir(), "--listen", "127.0.0.1:99999"}, noEnv, &stdout, &stderr)
		if code != 2 {
			t.Fatalf("got %d, want 2", code)
		}
	})
}

func TestRunContextCleanLifecycle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr bytes.Buffer

	done := make(chan int, 1)
	go func() {
		done <- runContext(ctx, []string{"--root", t.TempDir(), "--listen", "127.0.0.1:0"}, noEnv, &stdout, &stderr)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	code := <-done
	if code != 0 {
		t.Fatalf("got exit code %d, want 0; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	logs := stdout.String()
	if !strings.Contains(logs, "msg=start") || !strings.Contains(logs, "msg=stop") {
		t.Fatalf("expected start and stop logs, got %q", logs)
	}
}

func TestServeEndToEnd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv := newServer(ln.Addr().String(), newHandler(root))

	errCh := make(chan error, 1)
	go func() {
		errCh <- serve(ctx, srv, ln)
	}()

	resp, err := http.Get("http://" + ln.Addr().String() + "/hello.txt")
	if err != nil {
		t.Fatalf("GET failed: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != "hello world" {
		t.Fatalf("got %d %q", resp.StatusCode, string(body))
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("serve returned error on shutdown: %v", err)
	}
}

func TestServeListenerError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()

	srv := newServer(ln.Addr().String(), http.NotFoundHandler())
	if err := serve(context.Background(), srv, ln); err == nil {
		t.Fatal("expected error when listener is already closed")
	}
}
