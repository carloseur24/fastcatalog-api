package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestListFiltersAndPagination(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tenant := uuid.MustParse(tenantID)

	if _, err := Enqueue(ctx, pool, tenant, "test.a", map[string]string{"a": "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, pool, tenant, "test.b", map[string]string{"b": "1"}); err != nil {
		t.Fatal(err)
	}
	third, err := Enqueue(ctx, pool, tenant, "test.b", map[string]string{"b": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Enqueue(ctx, pool, tenant, "test.c", make(chan int)); err == nil {
		t.Fatal("Enqueue accepted an unencodable payload")
	}

	page, err := List(ctx, pool, tenant, ListFilter{Limit: 1})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("page = %+v", page)
	}
	next, err := List(ctx, pool, tenant, ListFilter{Cursor: page.NextCursor, Limit: 1})
	if err != nil || len(next.Items) != 1 {
		t.Fatalf("next page = %+v err=%v", next, err)
	}

	typed, err := List(ctx, pool, tenant, ListFilter{Type: "test.b"})
	if err != nil || len(typed.Items) != 2 {
		t.Fatalf("type filter = %+v err=%v", typed, err)
	}
	queued, err := List(ctx, pool, tenant, ListFilter{Status: "queued"})
	if err != nil || len(queued.Items) != 3 {
		t.Fatalf("status filter = %+v err=%v", queued, err)
	}

	got, err := Get(ctx, pool, tenant, third)
	if err != nil || got == nil || got.Type != "test.b" {
		t.Fatalf("Get = %+v err=%v", got, err)
	}
	if missing, err := Get(ctx, pool, tenant, uuid.New()); err != nil || missing != nil {
		t.Fatalf("missing Get = %+v err=%v", missing, err)
	}
}

func TestClaimWhenQueueIsEmpty(t *testing.T) {
	pool := setup(t)
	job, err := Claim(context.Background(), pool, "worker", time.Minute)
	if err != nil || job != nil {
		t.Fatalf("Claim = %+v, %v", job, err)
	}
}
