package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestWorkerExecutesAndCompletesJob(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	worker := NewWorker(pool, discardLogger())
	worker.Register("test.job", func(context.Context, Job) (any, error) {
		return map[string]string{"ok": "true"}, nil
	})

	id, err := Enqueue(ctx, pool, tenant, "test.job", map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	job, err := Claim(ctx, pool, worker.id, time.Minute)
	if err != nil || job == nil {
		t.Fatalf("Claim = %+v, %v", job, err)
	}
	worker.execute(ctx, job)

	got, err := Get(ctx, pool, tenant, id)
	if err != nil || got == nil {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	if got.Status != "done" {
		t.Fatalf("status = %q, want done", got.Status)
	}
	var result map[string]string
	if err := json.Unmarshal(got.Result, &result); err != nil || result["ok"] != "true" {
		t.Fatalf("result = %s", got.Result)
	}
}

func TestWorkerFailsUnknownAndHandlerErrors(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	worker := NewWorker(pool, discardLogger())
	if _, err := Enqueue(ctx, pool, tenant, "missing.handler", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	unknown, err := Claim(ctx, pool, worker.id, time.Minute)
	if err != nil || unknown == nil {
		t.Fatal(err)
	}
	worker.execute(ctx, unknown)
	got, _ := Get(ctx, pool, tenant, unknown.ID)
	if got == nil || got.LastError == "" {
		t.Fatalf("unknown job = %+v", got)
	}

	worker.Register("failing.job", func(context.Context, Job) (any, error) {
		return nil, errors.New("handler exploded")
	})
	if _, err := Enqueue(ctx, pool, tenant, "failing.job", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	failing, err := Claim(ctx, pool, worker.id, time.Minute)
	if err != nil || failing == nil {
		t.Fatal(err)
	}
	worker.execute(ctx, failing)
	got, _ = Get(ctx, pool, tenant, failing.ID)
	if got == nil || got.LastError != "handler exploded" {
		t.Fatalf("failing job = %+v", got)
	}
}

func TestWorkerRunStopsOnCancelledContext(t *testing.T) {
	pool := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewWorker(pool, discardLogger()).Run(ctx)
}

func TestExtendRenewsLease(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	if _, err := Enqueue(ctx, pool, tenant, "test.job", map[string]string{}); err != nil {
		t.Fatal(err)
	}
	job, err := Claim(ctx, pool, "worker", time.Minute)
	if err != nil || job == nil {
		t.Fatal(err)
	}
	if err := Extend(ctx, pool, job.ID, "worker", time.Hour); err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if err := Extend(ctx, pool, job.ID, "other-worker", time.Hour); !errors.Is(err, errLeaseLost) {
		t.Fatalf("Extend by non-owner = %v, want errLeaseLost", err)
	}
}

func TestNodeHandlerReportsExecutionFailure(t *testing.T) {
	handler := NodeHandler("/definitely/not/a/script.ts", time.Second)
	if _, err := handler(context.Background(), Job{Payload: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("NodeHandler succeeded with a missing script")
	}
}

func TestNodeBinaryHonorsConfiguredPath(t *testing.T) {
	t.Setenv("FC_NODE_BIN", " /usr/local/bin/node ")
	if got := nodeBinary(); got != "/usr/local/bin/node" {
		t.Fatalf("nodeBinary() = %q, want /usr/local/bin/node", got)
	}
}

func TestNodeBinaryResolvesExecutableOnPath(t *testing.T) {
	dir := t.TempDir()
	nodePath := filepath.Join(dir, "node")
	if err := os.WriteFile(nodePath, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // test stub must be executable so LookPath finds it.
		t.Fatal(err)
	}
	t.Setenv("FC_NODE_BIN", "")
	t.Setenv("PATH", dir)
	if got := nodeBinary(); got != nodePath {
		t.Fatalf("nodeBinary() = %q, want %q", got, nodePath)
	}
}
