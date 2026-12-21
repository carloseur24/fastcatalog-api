package jobs

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestAdminServiceEnqueueListAndGet(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)
	service := NewAdminService(pool)

	id, err := service.Enqueue(ctx, tenant, "test.job", map[string]string{"hello": "world"}, nil)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	job, err := service.Get(ctx, tenant, id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if job == nil || job.ID != id || job.Type != "test.job" || job.Status != "queued" {
		t.Fatalf("job = %+v", job)
	}

	page, err := service.List(ctx, tenant, ListFilter{Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != id {
		t.Fatalf("list = %+v", page)
	}

	missing, err := service.Get(ctx, tenant, uuid.New())
	if err != nil || missing != nil {
		t.Fatalf("missing Get = %+v, %v; want nil, nil", missing, err)
	}

	var audits int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM audit_log
		 WHERE tenant_id = $1 AND action = 'job.enqueue' AND entity_id = $2`,
		tenant, id).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("audit rows = %d, want 1", audits)
	}
}
