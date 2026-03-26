package emulator

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"cloud.google.com/go/datastore"
)

// TestMain allows the test binary to double as a fake gcloud subprocess when
// TEST_FAKE_GCLOUD=1 is set, avoiding the need for a separate fake binary.
func TestMain(m *testing.M) {
	if os.Getenv("TEST_FAKE_GCLOUD") == "1" {
		runFakeGcloud()
	}
	os.Exit(m.Run())
}

// runFakeGcloud is a minimal emulator stub. It serves a /shutdown endpoint
// that emits the trigger line the wrapper watches for, then exits.
func runFakeGcloud() {
	if pidFile := os.Getenv("TEST_FAKE_GCLOUD_PID_FILE"); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0644)
	}

	var hostPort string
	for _, arg := range os.Args {
		if v, ok := strings.CutPrefix(arg, "--host-port="); ok {
			hostPort = v
		}
	}
	if hostPort == "" {
		hostPort = "localhost:8080"
	}

	http.HandleFunc("/shutdown", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Delay briefly so the wrapper has time to call activateTrigger()
		// before we emit the trigger line, avoiding a race.
		go func() {
			time.Sleep(100 * time.Millisecond)
			fmt.Fprintln(os.Stderr, "INFO: Exporting emulator data to /tmp/fake-export")
			time.Sleep(50 * time.Millisecond)
			fmt.Fprintln(os.Stderr, "LegacySystemExit")
			time.Sleep(50 * time.Millisecond)
			os.Exit(0)
		}()
	})
	if err := http.ListenAndServe(hostPort, nil); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// buildWrapper compiles the wrapper binary and returns its directory and path.
func buildWrapper(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	binaryPath := filepath.Join(dir, "firestore-emulator-plus")
	cmd := exec.Command("go", "build", "-o", binaryPath, "..")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}
	return dir, binaryPath
}

// setupFakeGcloud symlinks the test binary into dir as "gcloud" and returns
// the extra environment variables needed to activate fake-gcloud mode.
func setupFakeGcloud(t *testing.T, dir string) []string {
	t.Helper()
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(testBinary, filepath.Join(dir, "gcloud")); err != nil {
		t.Fatal(err)
	}
	return []string{"TEST_FAKE_GCLOUD=1"}
}

// logScanner reads lines from r, forwards them to stderr, and makes them
// available for waitForLine assertions.
type logScanner struct {
	ch chan string
}

func newLogScanner(r io.Reader) *logScanner {
	ls := &logScanner{ch: make(chan string, 256)}
	go func() {
		defer close(ls.ch)
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			line := scanner.Text()
			fmt.Fprintln(os.Stderr, line)
			ls.ch <- line
		}
	}()
	return ls
}

// waitForLine fails the test if a line containing substr is not seen within
// 1 second.
func (ls *logScanner) waitForLine(t *testing.T, substr string) {
	t.Helper()
	timeout := time.After(1 * time.Second)
	for {
		select {
		case line, ok := <-ls.ch:
			if !ok {
				t.Errorf("log stream closed without seeing line containing %q", substr)
				return
			}
			if strings.Contains(line, substr) {
				return
			}
		case <-timeout:
			t.Errorf("timed out after 1s waiting for log line containing %q", substr)
			return
		}
	}
}

// freePort returns a port that is free to listen on.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// waitForEmulator polls the emulator's HTTP endpoint until it responds or the
// deadline is exceeded.
func waitForEmulator(t *testing.T, port int) {
	t.Helper()
	url := fmt.Sprintf("http://localhost:%d/", port)
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("timed out waiting for emulator to be ready")
}

// TestSignalKillsProcessGroup verifies that sending SIGTERM to the wrapper
// calls /shutdown, waits for the export-complete trigger line, kills the
// process group, and logs the expected messages.
func TestSignalKillsProcessGroup(t *testing.T) {
	fakeDir, binaryPath := buildWrapper(t)
	fakeEnv := setupFakeGcloud(t, fakeDir)
	port := freePort(t)
	pidFile := filepath.Join(fakeDir, "gcloud.pid")

	cmd := exec.Command(binaryPath, "--port", strconv.Itoa(port))
	cmd.Env = append(append(os.Environ(), fakeEnv...),
		"PATH="+fakeDir+":"+os.Getenv("PATH"),
		"TEST_FAKE_GCLOUD_PID_FILE="+pidFile,
	)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	ls := newLogScanner(stderrPipe)

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Wait for the fake gcloud to write its PID, indicating it has started.
	var gcloudPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(pidFile)
		if err == nil {
			fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &gcloudPID)
			if gcloudPID > 0 {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if gcloudPID == 0 {
		t.Fatal("timed out waiting for fake gcloud to start")
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	ls.waitForLine(t, "shutting down...")
	ls.waitForLine(t, "waiting for emulator to export and stop...")
	ls.waitForLine(t, "export complete after")
	ls.waitForLine(t, "emulator stopped")

	_ = cmd.Wait()

	// Verify the fake gcloud process is also dead.
	proc, err := os.FindProcess(gcloudPID)
	if err != nil {
		return // already gone
	}
	if err := proc.Signal(syscall.Signal(0)); err == nil {
		t.Error("fake gcloud process is still alive after shutdown")
	}
}

// TestEmulatorPutAndGet starts the real Firestore emulator, writes an entity,
// and reads it back.
func TestEmulatorPutAndGet(t *testing.T) {
	if _, err := exec.LookPath("gcloud"); err != nil {
		t.Fatal(err)
	}

	_, binaryPath := buildWrapper(t)
	port := freePort(t)

	cmd := exec.Command(binaryPath, "--port", strconv.Itoa(port))
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	})

	waitForEmulator(t, port)

	ctx := context.Background()
	t.Setenv("DATASTORE_EMULATOR_HOST", fmt.Sprintf("localhost:%d", port))
	client, err := datastore.NewClient(ctx, "test-project")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	type Entity struct {
		Value string
	}

	want := &Entity{Value: "hello"}
	key, err := client.Put(ctx, datastore.IncompleteKey("test", nil), want)
	if err != nil {
		t.Fatal(err)
	}

	got := &Entity{}
	if err := client.Get(ctx, key, got); err != nil {
		t.Fatal(err)
	}
	if got.Value != want.Value {
		t.Errorf("got %q, want %q", got.Value, want.Value)
	}
}

// TestPersistence verifies that data written during one emulator run survives
// across a restart via the --backing-file flag.
func TestPersistence(t *testing.T) {
	if _, err := exec.LookPath("gcloud"); err != nil {
		t.Fatal(err)
	}

	_, binaryPath := buildWrapper(t)
	backingFile := filepath.Join(t.TempDir(), "data.tar.gz")
	port := freePort(t)

	startEmulator := func() (*exec.Cmd, func()) {
		cmd := exec.Command(binaryPath,
			"--port", strconv.Itoa(port),
			"--backing-file", backingFile,
		)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		waitForEmulator(t, port)
		stop := func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_ = cmd.Wait()
		}
		return cmd, stop
	}

	ctx := context.Background()
	t.Setenv("DATASTORE_EMULATOR_HOST", fmt.Sprintf("localhost:%d", port))

	// First run: write an entity and stop cleanly.
	_, stop := startEmulator()

	client, err := datastore.NewClient(ctx, "test-project")
	if err != nil {
		t.Fatal(err)
	}

	type Entity struct{ Value string }
	key, err := client.Put(ctx, datastore.IncompleteKey("Thing", nil), &Entity{Value: "persisted"})
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	stop()

	// Second run: verify the entity survived the restart.
	_, stop2 := startEmulator()
	defer stop2()

	client2, err := datastore.NewClient(ctx, "test-project")
	if err != nil {
		t.Fatal(err)
	}
	defer client2.Close()

	got := &Entity{}
	if err := client2.Get(ctx, key, got); err != nil {
		t.Fatal(err)
	}
	if got.Value != "persisted" {
		t.Errorf("got %q, want %q", got.Value, "persisted")
	}
}

// TestEmulatorExitError verifies that when gcloud exits with a non-zero exit
// code, the wrapper also exits with a non-zero exit code.
func TestEmulatorExitError(t *testing.T) {
	dir, binaryPath := buildWrapper(t)

	script := "#!/bin/bash\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(binaryPath)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if err := cmd.Run(); err == nil {
		t.Fatal("expected wrapper to exit with a non-zero exit code, but it exited successfully")
	}
}
