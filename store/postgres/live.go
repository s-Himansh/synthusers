package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/s-Himansh/synthusers"
)

// The live bridge fans the engine's live events across instances over
// Postgres LISTEN/NOTIFY: every event this instance emits is NOTIFYed on
// the synthusers_live channel, and events NOTIFYed by other instances are
// re-emitted into the local hub. A dashboard attached to any shard of the
// fleet therefore sees the whole fleet's live runs — without a bus, live
// events stay per-instance.

const liveChannel = "synthusers_live"

// pgNotifyMax stays safely under Postgres' 8000-byte NOTIFY payload limit.
const pgNotifyMax = 7500

// liveEnvelope wraps an event crossing Postgres, carrying the sender's
// identity so instances can ignore their own broadcasts.
type liveEnvelope struct {
	From  string               `json:"from"`
	Event synthusers.LiveEvent `json:"event"`
}

// StartLiveBridge wires the engine's live events to Postgres NOTIFY and
// starts a listener that feeds other instances' events into the local hub.
// Call it once per engine, before Start. The returned func stops the
// bridge (releasing its listen connection); the underlying store keeps
// working independently of it.
func (s *Store) StartLiveBridge(ctx context.Context, eng *synthusers.Engine, logger *slog.Logger) (func(), error) {
	if logger == nil {
		logger = slog.Default()
	}
	from, err := newInstanceID()
	if err != nil {
		return nil, fmt.Errorf("instance id: %w", err)
	}

	bridgeCtx, cancel := context.WithCancel(ctx)
	eng.UseLiveBus(&pgNotifier{pool: s.pool, from: from, logger: logger})

	// Listener: one dedicated connection holding the LISTEN; on any stream
	// error, drop it and reconnect (Postgres may have restarted, dropped
	// idle connections, or failed over).
	go func() {
		for bridgeCtx.Err() == nil {
			pc, err := s.pool.Acquire(bridgeCtx)
			if err != nil {
				if bridgeCtx.Err() != nil {
					return
				}
				logger.Warn("live bridge: acquire failed; retrying", "err", err)
				sleepBridge(bridgeCtx, time.Second)
				continue
			}
			if _, err := pc.Conn().Exec(bridgeCtx, "LISTEN "+liveChannel); err != nil {
				pc.Release()
				if bridgeCtx.Err() != nil {
					return
				}
				logger.Warn("live bridge: listen failed; retrying", "err", err)
				sleepBridge(bridgeCtx, time.Second)
				continue
			}
			for bridgeCtx.Err() == nil {
				n, err := pc.Conn().WaitForNotification(bridgeCtx)
				if err != nil {
					break // connection problem: reacquire below
				}
				var env liveEnvelope
				if json.Unmarshal([]byte(n.Payload), &env) != nil || env.From == from {
					continue
				}
				eng.IngestLiveEvent(env.Event)
			}
			pc.Release()
			if bridgeCtx.Err() == nil {
				logger.Warn("live bridge: notification stream broke; reconnecting")
				sleepBridge(bridgeCtx, time.Second)
			}
		}
	}()

	return cancel, nil
}

// pgNotifier implements synthusers.LiveBus on Postgres NOTIFY.
type pgNotifier struct {
	pool   *pgxpool.Pool
	from   string
	logger *slog.Logger
}

// Publish forwards one event to the other instances. It never blocks the
// run path for long: a 5s ceiling with the local run unaffected on failure.
func (n *pgNotifier) Publish(ev synthusers.LiveEvent) {
	payload := clipNotifyPayload(liveEnvelope{From: n.from, Event: ev})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := n.pool.Exec(ctx,
		`SELECT pg_notify($1, $2)`, liveChannel, payload); err != nil {
		n.logger.Warn("live bridge: publish failed", "err", err)
	}
}

// clipNotifyPayload marshals the envelope, progressively dropping long
// fields so the payload fits Postgres' NOTIFY limit.
func clipNotifyPayload(env liveEnvelope) string {
	must := func() string { b, _ := json.Marshal(env); return string(b) }
	out := must()
	if len(out) <= pgNotifyMax {
		return out
	}
	if len(env.Event.Summary) > 200 {
		env.Event.Summary = env.Event.Summary[:200]
	}
	if len(env.Event.Err) > 200 {
		env.Event.Err = env.Event.Err[:200]
	}
	if len(env.Event.URL) > 500 {
		env.Event.URL = env.Event.URL[:500]
	}
	if out = must(); len(out) <= pgNotifyMax {
		return out
	}
	env.Event.Summary, env.Event.Err = "", ""
	return must()
}

func newInstanceID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func sleepBridge(ctx context.Context, d time.Duration) {
	if ctx.Err() != nil {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
