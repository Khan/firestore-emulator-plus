package emulator

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	arg "github.com/alexflint/go-arg"
)

const logPrefix = "stderr: [firestore-emulator-plus] "

func log(format string, a ...any) {
	fmt.Fprintf(os.Stderr, logPrefix+format+"\n", a...)
}

type args struct {
	Host        string `arg:"--host" default:"localhost" help:"host the Firestore emulator listens on"`
	Port        int    `arg:"--port" default:"8080" help:"port the Firestore emulator listens on"`
	Project     string `arg:"--project" help:"Google Cloud project ID"`
	BackingFile string `arg:"--backing-file" placeholder:"FILE" help:"path to tar.gz file for persistent emulator data"`
}

func Main() {
	var a args
	arg.MustParse(&a)
	if err := run(a); err != nil {
		if ee, ok := err.(*exitCodeError); ok {
			os.Exit(ee.code)
		}
		log("%v", err)
		os.Exit(1)
	}
}

// exitCodeError signals that the process should exit with a specific code.
// Code is expected to log any corresponding message itself, so no message is
// included.
type exitCodeError struct{ code int }

func (e *exitCodeError) Error() string { return fmt.Sprintf("exit code %d", e.code) }

func run(a args) error {
	// Always create an export dir so the emulator saves state on a clean exit.
	exportTmpDir, err := os.MkdirTemp("", "firestore-emulator-export-*")
	if err != nil {
		return fmt.Errorf("creating export temp dir: %w", err)
	}
	defer os.RemoveAll(exportTmpDir)

	gcloudArgs := []string{
		"emulators", "firestore", "start",
		"--database-mode=datastore-mode",
		fmt.Sprintf("--host-port=%s:%d", a.Host, a.Port),
		"--export-on-exit=" + exportTmpDir,
	}
	if a.Project != "" {
		gcloudArgs = append(gcloudArgs, "--project="+a.Project)
	}

	if a.BackingFile != "" {
		if _, err := os.Stat(a.BackingFile); err == nil {
			importTmpDir, err := os.MkdirTemp("", "firestore-emulator-import-*")
			if err != nil {
				return fmt.Errorf("creating import temp dir: %w", err)
			}
			defer os.RemoveAll(importTmpDir)

			if err := untar(a.BackingFile, importTmpDir); err != nil {
				return fmt.Errorf("untarring backing file: %w", err)
			}
			metadataFile, err := findFileSuffix(importTmpDir, ".overall_export_metadata")
			if err != nil {
				return fmt.Errorf("finding metadata file: %w", err)
			}
			gcloudArgs = append(gcloudArgs, "--import-data="+metadataFile)
		}
	}

	// triggerString is a substring of the line the emulator writes to stderr
	// after /shutdown is called and the export completes. When we see it we
	// know it's safe to kill the process group.
	const triggerString = "LegacySystemExit"

	stderrWriter := &prefixWriter{
		prefix:     "stderr: ",
		w:          os.Stderr,
		seenSubstr: "INFO: Exporting emulator data to",
		seenCh:     make(chan struct{}),
		trigger:    triggerString,
		triggerCh:  make(chan struct{}),
	}

	cmd := exec.Command("gcloud", gcloudArgs...)
	cmd.Stdout = &prefixWriter{prefix: "stdout: ", w: os.Stdout}
	cmd.Stderr = stderrWriter
	cmd.Stdin = os.Stdin
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start emulator: %w", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case <-sigCh:
		// Print a blank line so the next log line appears on its own line
		// rather than after the ^C that the terminal echoes on Ctrl-C.
		fmt.Fprintln(os.Stderr)
		log("shutting down...")
		shutdownStart := time.Now()
		shutdown(a.Host, a.Port)
		log("waiting for emulator to export and stop...")
		stderrWriter.activateTrigger()

		// Phase 1: wait up to 10s for the export-start log line.
		var timedOut bool
		select {
		case <-stderrWriter.seenCh:
			// Phase 2: export has started; wait up to 60s for it to finish.
			select {
			case <-stderrWriter.triggerCh:
				log("export complete after %v, killing emulator process group", time.Since(shutdownStart).Truncate(time.Millisecond))
				killProcessGroup(cmd)
				<-done
			case <-done:
				log("emulator exited on its own")
			case <-time.After(60 * time.Second):
				log("timed out after 60s waiting for export to complete, killing emulator process group")
				killProcessGroup(cmd)
				<-done
				timedOut = true
			}
		case <-stderrWriter.triggerCh:
			// If no data has been written to the emulator, the emulator won't
			// produce an export.
			log("emulator stopped without exporting (probably no new data was written), killing emulator process group")
			killProcessGroup(cmd)
			<-done
		case <-done:
			log("emulator exited on its own")
		case <-time.After(10 * time.Second):
			log("timed out after 10s waiting for export to start, killing emulator process group")
			killProcessGroup(cmd)
			<-done
			timedOut = true
		}
		log("emulator stopped")
		if a.BackingFile != "" {
			if stderrWriter.seen() {
				log("saving backing file...")
				if err := saveExport(exportTmpDir, a.BackingFile); err != nil {
					return fmt.Errorf("saving backing file: %w", err)
				}
			} else {
				log("no emulator data was exported, nothing to save")
			}
		}
		if timedOut {
			return &exitCodeError{code: 2}
		}
	case err := <-done:
		if err != nil {
			return fmt.Errorf("emulator exited: %w", err)
		}
	}
	return nil
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// shutdown calls the emulator's REST shutdown endpoint.
func shutdown(host string, port int) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	url := fmt.Sprintf("http://%s:%d/shutdown", host, port)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		log("shutdown request failed: %v", err)
		return
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log("shutdown request failed: %v", err)
		return
	}
	resp.Body.Close()
}
