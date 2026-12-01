package workerstatus_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/memory"
	"recordingmcp/internal/workerstatus"
)

func TestHeartbeatAfterRetirementPurge(t *testing.T) {
	store, err := memory.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := t.Context()
	db := store.DB()
	now := time.Now()
	h := workerstatus.Heartbeat{WorkerID: "running-worker", PID: 1}
	if err := workerstatus.WriteHeartbeat(ctx, db, h, now); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginProfileRetirement(ctx, "retirement-operation"); err != nil {
		t.Fatal(err)
	}
	if err := store.PurgeRetiredProfile(ctx); err != nil {
		t.Fatal(err)
	}
	if err := workerstatus.WriteHeartbeat(ctx, db, h, now.Add(time.Second)); err == nil || !strings.Contains(err.Error(), "profile is permanently retired") {
		t.Fatalf("heartbeat after purge returned %v", err)
	}
	if rows, err := workerstatus.ReadHeartbeats(ctx, db, now, time.Minute); err != nil || len(rows) != 0 {
		t.Fatalf("heartbeats after purge = %+v, err = %v", rows, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := workerstatus.WriteHeartbeat(cancelled, db, h, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write returned %v", err)
	}
}
