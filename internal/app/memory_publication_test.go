package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestMemoryPublicationAcrossHandlers(t *testing.T) {
	store := testStore(t)
	a, b := testServer(t, store), testServer(t, store)
	one, two := a.memory, b.memory
	if err := store.PutSetting(t.Context(), memorySettingKey, 180); err != nil {
		t.Fatal(err)
	}
	if a.memory.Snapshot().LimitMiB != 180 || b.memory.Snapshot().LimitMiB != 180 {
		t.Fatal("direct save failed to publish")
	}
	if err := store.PutSetting(t.Context(), memorySettingKey, 31); err == nil {
		t.Fatal("invalid direct write accepted")
	}
	if s := mustSettings(t, b, ""); s.MemoryLimit.value != 180 || b.memory.Snapshot().LimitMiB != 180 {
		t.Fatal("bad write changed runtime or database")
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			server := []*Server{a, b}[i%2]
			for j := range 20 {
				patch := ""
				if i%3 != 0 {
					patch = fmt.Sprintf(`{"memory_limit_mib":%d}`, 100+i*20+j)
				}
				r := requestSettings(server, patch)
				var got struct {
					Value  int64 `json:"memory_limit_mib"`
					Memory struct {
						Value int64 `json:"memory_limit_mib"`
					} `json:"memory"`
				}
				if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &got) != nil || got.Value == 0 || got.Memory.Value != got.Value {
					t.Errorf("inconsistent response: %d DB=%d runtime=%d", r.Code, got.Value, got.Memory.Value)
					return
				}
			}
		})
	}
	wg.Wait()
	last := mustSettings(t, a, "")
	if a.memory != one || b.memory != two || one.Snapshot().LimitMiB != last.MemoryLimit.value || two.Snapshot().LimitMiB != last.MemoryLimit.value {
		t.Fatal("lost or replaced the controller")
	}
	a.CloseUpstreams()
	a.CloseUpstreams()
	if err := store.PutSetting(t.Context(), memorySettingKey, 333); err != nil {
		t.Fatal(err)
	}
	if one.Snapshot().LimitMiB == 333 || two.Snapshot().LimitMiB != 333 {
		t.Fatal("retained a closed controller or skipped a live subscriber")
	}
}

func TestMemoryTransactionGuardsRevision(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	current := mustSettings(t, s, "")
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, v := range []int64{64, 128} {
		go func() {
			var patch settingsPatch
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"memory_limit_mib":%d,"revision":%q}`, v, current.Revision)), &patch); err != nil {
				done <- err
				return
			}
			<-start
			// Bypass the HTTP mutex to exercise SQLite's revision check directly.
			_, err := store.patchSettings(t.Context(), patch, s.gateway.allowPrivate())
			done <- err
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first != nil {
		first, second = second, first
	}
	var conflict *APIError
	if first != nil || !errors.As(second, &conflict) || conflict.Status != 409 || conflict.Code != "config_conflict" {
		t.Fatalf("expected a winner and a conflict, got %v %v", first, second)
	}
	if got := mustSettings(t, s, ""); got.MemoryLimit.value != s.memory.Snapshot().LimitMiB {
		t.Fatal("commit publication reordered")
	}
}

func TestMemoryNoExtraDBReads(t *testing.T) {
	store := testStore(t)
	s := testServer(t, store)
	store.db.SetMaxOpenConns(1)
	conn, err := store.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	before := store.db.Stats().WaitCount
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			_ = s.memory.Snapshot()
		}
	}()
	select {
	case <-ctx.Done():
		t.Fatal("sampler waited for SQLite")
	case <-done:
	}
	if store.db.Stats().WaitCount != before {
		t.Fatal("snapshot queried a connection")
	}
}
