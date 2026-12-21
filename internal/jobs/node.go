package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// NodeHandler adapts an existing scripts/*.ts worker to the queue.
//
// The payload is written to a temporary file and passed as --payload; the script
// must print a JSON object on stdout. Exit code and stderr are preserved in the
// job error so the admin can see what happened.
func NodeHandler(script string, timeout time.Duration) Handler {
	return func(ctx context.Context, job Job) (any, error) {
		file, err := os.CreateTemp("", "fc-job-*.json")
		if err != nil {
			return nil, fmt.Errorf("payload file: %w", err)
		}
		defer func() { _ = os.Remove(file.Name()) }()

		if _, err := file.Write(job.Payload); err != nil {
			_ = file.Close()
			return nil, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}

		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		cmd := exec.CommandContext(runCtx, "node", "--import", "tsx", script, "--payload", file.Name()) //nolint:gosec // script path comes from operator configuration, not request input.
		cmd.Dir = os.Getenv("FC_REPO_ROOT")

		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("%s: %w: %s", script, err, stderr.String())
		}

		var result any
		if len(bytes.TrimSpace(stdout.Bytes())) == 0 {
			return map[string]string{"status": "ok"}, nil
		}
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			return nil, fmt.Errorf("%s printed non-JSON output: %w", script, err)
		}
		return result, nil
	}
}
