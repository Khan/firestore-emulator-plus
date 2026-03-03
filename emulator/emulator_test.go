package emulator

import (
	"context"
	"fmt"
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

// TestSignalKillsProcessGroup verifies that sending SIGTERM to the wrapper
// kills the entire process group, including gcloud's child processes.
func TestSignalKillsProcessGroup(t *testing.T) {
	dir, binaryPath := buildWrapper(t)

	// Write a fake gcloud that starts a sleep subprocess (simulating the Java
	// emulator) and records its PID, then waits for it.
	childPIDFile := filepath.Join(dir, "child.pid")
	script := fmt.Sprintf("#!/bin/bash\nsleep 100 &\necho $! > %s\nwait\n", childPIDFile)
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	// Run the wrapper with our fake gcloud prepended to PATH.
	cmd := exec.Command(binaryPath)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Poll until the child PID file appears, meaning gcloud has started its
	// subprocess.
	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(childPIDFile)
		if err == nil {
			fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &childPID)
			if childPID > 0 {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if childPID == 0 {
		t.Fatal("timed out waiting for child process to start")
	}

	// Send SIGTERM to the wrapper and wait for it to exit.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	// Verify the grandchild (sleep) is also dead.
	proc, err := os.FindProcess(childPID)
	if err != nil {
		return // already gone
	}
	if err := proc.Signal(syscall.Signal(0)); err == nil {
		t.Error("grandchild process is still alive after SIGTERM")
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
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("timed out waiting for emulator to be ready")
}

// TestEmulatorPutAndGet starts the real Firestore emulator and verifies that
// an entity written via the Datastore client can be read back correctly.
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

// TestEmulatorExitError verifies that when gcloud exits with a non-zero exit
// code, the wrapper also exits with a non-zero exit code.
func TestEmulatorExitError(t *testing.T) {
	dir, binaryPath := buildWrapper(t)

	// Write a fake gcloud that exits immediately with a non-zero exit code.
	script := "#!/bin/bash\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(binaryPath)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected wrapper to exit with a non-zero exit code, but it exited successfully")
	}
}
