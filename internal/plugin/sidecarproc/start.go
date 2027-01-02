package sidecarproc

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// The sandbox launcher owns the child pipe ends normally closed by cmd.Start.
// No sandbox error may fall back to a normal user process.
func Start(cmd *exec.Cmd, job *SidecarJob, sandbox, id string) (func(), error) {
	if sandbox != "" {
		files := [3]*os.File{cmd.Stdin.(*os.File), cmd.Stdout.(*os.File), cmd.Stderr.(*os.File)}
		for _, f := range files {
			defer f.Close()
		}
		if sandbox != pluginproto.SandboxAppContainer {
			return nil, fmt.Errorf("unsupported sandbox %q", sandbox)
		}
		return StartAppContainer(cmd, files, job, id)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if err := job.Assign(cmd.Process.Pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("assign sidecar to job: %w", err)
	}
	return nil, nil
}
