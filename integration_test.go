//go:build integration && linux

package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func runCmd(t *testing.T, program string, args ...string) string {
	t.Helper()
	cmd := exec.Command(program, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", program, strings.Join(args, " "), err, string(b)+stderr.String())
	}
	return strings.TrimSpace(string(b))
}

func waitHTTP(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("server at %s did not start in time", addr)
}

func exerciseHTTP(t *testing.T, baseURL string) {
	t.Helper()
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// Listing and defensive headers.
	resp, err := client.Get(baseURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "hello.txt") {
		t.Fatalf("GET / = %d %q", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), ".secret") || strings.Contains(string(body), "link.txt") {
		t.Fatalf("listing leaked hidden or symlink entry: %s", string(body))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("missing defensive headers: %v", resp.Header)
	}

	// Sort query.
	resp, err = client.Get(baseURL + "/?sort=-size")
	if err != nil {
		t.Fatalf("GET /?sort=-size: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /?sort=-size = %d", resp.StatusCode)
	}

	// Directory redirect without trailing slash.
	resp, err = client.Get(baseURL + "/sub")
	if err != nil {
		t.Fatalf("GET /sub: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/sub/" {
		t.Fatalf("GET /sub = %d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// File download + Range.
	req, err := http.NewRequest(http.MethodGet, baseURL+"/hello.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-4")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("Range GET: %v", err)
	}
	part, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusPartialContent || string(part) != "hello" {
		t.Fatalf("Range GET = %d %q", resp.StatusCode, string(part))
	}

	// Hidden file, symlink, and traversal rejected.
	for _, p := range []string{"/.secret", "/link.txt", "/../etc/passwd"} {
		resp, err = client.Get(baseURL + p)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", p, resp.StatusCode)
		}
	}

	// POST rejected with 405.
	resp, err = client.Post(baseURL+"/", "text/plain", nil)
	if err != nil {
		t.Fatalf("POST /: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST / = %d, want 405", resp.StatusCode)
	}
}

func traceBinary(t *testing.T, dir, binary, srvDir string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	tracePath := filepath.Join(dir, "syscalls.trace")
	cmd := exec.Command("strace", "-f", "-qq", "-s", "0", "-o", tracePath, binary, "--listen", addr, "--root", srvDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start strace: %v", err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	})
	waitHTTP(t, addr)
	exerciseHTTP(t, "http://"+addr)
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	_ = cmd.Wait()

	data, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	re := regexp.MustCompile(`(?m)^\d+\s+([a-z_0-9]+)\(`)
	for _, m := range re.FindAllStringSubmatch(string(data), -1) {
		seen[m[1]] = true
	}
	var names []string
	for name := range seen {
		names = append(names, name)
	}
	slices.Sort(names)
	if len(names) == 0 {
		t.Fatal("empty syscall trace")
	}
	t.Logf("%s syscalls: %s", runtime.GOARCH, strings.Join(names, " "))
}

func TestDockerIntegration(t *testing.T) {
	dir := t.TempDir()
	srvDir := filepath.Join(dir, "srv")
	if err := os.MkdirAll(filepath.Join(srvDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srvDir, "hello.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srvDir, ".secret"), []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srvDir, "sub", "nested.txt"), []byte("nested"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(srvDir, "hello.txt"), filepath.Join(srvDir, "link.txt")); err != nil {
		t.Fatal(err)
	}

	// Build native binary and trace its syscalls.
	binary := filepath.Join(dir, "dirlist")
	build := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, string(out))
	}
	traceBinary(t, dir, binary, srvDir)

	// Build and run confined container with dirlist-seccomp.json.
	tag := "dirlist-test:" + strconv.FormatInt(time.Now().UnixNano(), 36)
	name := "dirlist-test-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	goVer := strings.TrimPrefix(runCmd(t, "go", "env", "GOVERSION"), "go")
	runCmd(t, "docker", "build", "--build-arg", "GO_IMAGE=golang:"+goVer, "-t", tag, ".")
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", "-f", tag).Run() })

	seccompPath, err := filepath.Abs("dirlist-seccomp.json")
	if err != nil {
		t.Fatal(err)
	}
	runCmd(t, "docker", "run", "-d",
		"--name", name,
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		"--security-opt=seccomp="+seccompPath,
		"--memory=32m",
		"--pids-limit=32",
		"--cpus=1",
		"--user=65534:65534",
		"-e", "GOMAXPROCS=1",
		"-e", "GOGC=20",
		"-e", "GOMEMLIMIT=8MiB",
		"-p", "127.0.0.1::8080",
		"-v", srvDir+":/srv:ro",
		tag, "--listen", ":8080", "--root", "/srv",
	)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })

	addr := runCmd(t, "docker", "port", name, "8080/tcp")
	waitHTTP(t, addr)
	exerciseHTTP(t, "http://"+addr)

	mem := runCmd(t, "docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", name)
	t.Logf("%s container memory: %s", runtime.GOARCH, mem)
	if outPath := os.Getenv("DIRLIST_TEST_MEMORY_FILE"); outPath != "" {
		line := fmt.Sprintf("%s: %s\n", runtime.GOARCH, mem)
		if err := os.WriteFile(outPath, []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
