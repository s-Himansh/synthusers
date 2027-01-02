package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	embeddedpostgres "github.com/fergusstrange/embedded-postgres"

	"github.com/s-Himansh/synthusers"
)

// TestLiveBridgeCrossInstance: two engines over two pools of the same
// database exchange live events through LISTEN/NOTIFY, and an instance
// never receives its own broadcast twice (local copy + bridge echo).
func TestLiveBridgeCrossInstance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const port = 25434
	pg := embeddedpostgres.NewDatabase(
		embeddedpostgres.DefaultConfig().
			Version(embeddedpostgres.V17).
			Port(port).
			Username("test").
			Password("test").
			Database("test").
			RuntimePath(t.TempDir() + "/pgdata").
			CachePath(t.TempDir() + "/pgcache").
			Logger(nil),
	)
	if err := pg.Start(); err != nil {
		t.Skipf("embedded postgres could not start: %v", err)
	}
	defer func() { _ = pg.Stop() }()

	dsn := fmt.Sprintf("postgres://test:test@127.0.0.1:%d/test?sslmode=disable", port)
	sA, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect A: %v", err)
	}
	defer sA.Close()
	sB, err := New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect B: %v", err)
	}
	defer sB.Close()

	engA := synthusers.New(synthusers.Config{}, sA)
	engB := synthusers.New(synthusers.Config{}, sB)

	stopA, err := sA.StartLiveBridge(ctx, engA, nil)
	if err != nil {
		t.Fatalf("bridge A: %v", err)
	}
	defer stopA()
	stopB, err := sB.StartLiveBridge(ctx, engB, nil)
	if err != nil {
		t.Fatalf("bridge B: %v", err)
	}
	defer stopB()

	subA, eventsA, cancelA := engA.SubscribeLive()
	defer cancelA()
	subB, eventsB, cancelB := engB.SubscribeLive()
	defer cancelB()

	// Give both listeners a moment to reach their LISTEN state.
	time.Sleep(300 * time.Millisecond)

	ev := synthusers.LiveEvent{Kind: synthusers.LivePage, TargetID: "shop",
		Persona: "chrome-linux", URL: "https://shop.test/products/1"}
	engA.EmitLiveEvent(ev)

	waitFor := func(t *testing.T, events <-chan synthusers.LiveEvent, want int, what string) []synthusers.LiveEvent {
		t.Helper()
		var got []synthusers.LiveEvent
		deadline := time.After(3 * time.Second)
		for len(got) < want {
			select {
			case e := <-events:
				got = append(got, e)
			case <-deadline:
				t.Fatalf("%s: got %d of %d expected events", what, len(got), want)
			}
		}
		return got
	}

	// A: exactly its own local copy — no bridge echo of itself.
	gotA := waitFor(t, eventsA, 1, "instance A")
	if len(gotA) != 1 {
		t.Fatalf("instance A must see its own event exactly once, got %d", len(gotA))
	}
	// B: the event crossed the bridge.
	gotB := waitFor(t, eventsB, 1, "instance B")
	if gotB[0].TargetID != "shop" || gotB[0].Persona != "chrome-linux" {
		t.Fatalf("instance B got wrong event: %+v", gotB[0])
	}
	if len(subA) != 0 || len(subB) != 0 {
		// backlog was subscribed before the emit; both must be empty
		t.Fatalf("unexpected backlog: A=%d B=%d", len(subA), len(subB))
	}

	// And the other direction.
	engB.EmitLiveEvent(synthusers.LiveEvent{Kind: synthusers.LiveIssue, TargetID: "shop",
		Summary: "broken img on B"})
	waitFor(t, eventsA, 1, "instance A (from B)")
	waitFor(t, eventsB, 1, "instance B (own)")
}
