package emulator

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	arg "github.com/alexflint/go-arg"
)

const logPrefix = "stderr: [firestore-emulator-plus] "

func log(format string, a ...any) {
	fmt.Fprintf(os.Stderr, logPrefix+format+"\n", a...)
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

type args struct {
	Host string `arg:"--host" default:"localhost" help:"host the Firestore emulator listens on"`
	Port int    `arg:"--port" default:"8080" help:"port the Firestore emulator listens on"`
}

func Main() {
	var a args
	arg.MustParse(&a)
	if err := run(a); err != nil {
		log("%v", err)
		os.Exit(1)
	}
}

func run(a args) error {
	gcloudArgs := []string{
		"emulators", "firestore", "start",
		"--database-mode=datastore-mode",
		fmt.Sprintf("--host-port=%s:%d", a.Host, a.Port),
	}

	cmd := exec.Command("gcloud", gcloudArgs...)
	cmd.Stdout = &prefixWriter{prefix: "stdout: ", w: os.Stdout}
	cmd.Stderr = &prefixWriter{prefix: "stderr: ", w: os.Stderr}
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
		killProcessGroup(cmd)
		<-done
		log("emulator stopped")
	case err := <-done:
		if err != nil {
			return fmt.Errorf("emulator exited: %w", err)
		}
	}
	return nil
}

