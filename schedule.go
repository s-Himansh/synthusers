package synthusers

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"time"
)

type job struct {
	targetID string
	force    bool
}

// TriggerRun schedules an immediate (asynchronous) run of a target.
func (e *Engine) TriggerRun(targetID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inFlight[targetID] {
		return fmt.Errorf("target %q already running", targetID)
	}
	select {
	case e.jobs <- job{targetID: targetID, force: true}:
		return nil
	default:
		return fmt.Errorf("run queue is full")
	}
}

// Start launches the scheduler and the worker pool. It returns immediately;
// cancel the context to stop the fleet.
func (e *Engine) Start(ctx context.Context) {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.mu.Unlock()

	// seed lastRun so that first visits are spread over the default interval
	// (or a target's own, when shorter): a fleet does not all fire at startup,
	// and a rarely visited target does not wait its whole interval.
	now := e.cfg.Now()
	targets, _ := e.store.ListTargets(ctx)
	for _, t := range targets {
		if e.cfg.ShardCount > 1 && shardOf(t.ID, e.cfg.ShardCount) != e.cfg.ShardIndex {
			continue
		}
		interval := e.intervalOf(t)
		spread := max(1, uint32(min(interval, e.cfg.Interval).Seconds()))
		jitter := time.Duration(fnv32a(t.ID)%spread) * time.Second
		e.lastRun[t.ID] = now.Add(jitter - interval)
	}

	for i := 0; i < e.cfg.Workers; i++ {
		go e.worker(ctx, i)
	}
	go e.scheduleLoop(ctx)
	e.logger.Info("engine started",
		"workers", e.cfg.Workers,
		"shard", fmt.Sprintf("%d/%d", e.cfg.ShardIndex, e.cfg.ShardCount),
		"interval", e.cfg.Interval,
		"targets", len(targets))
}

func (e *Engine) scheduleLoop(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			e.scheduleDue(ctx)
		}
	}
}

// intervalOf is how often a target is visited.
func (e *Engine) intervalOf(t Target) time.Duration {
	if d := t.Interval.Std(); d > 0 {
		return d
	}
	return e.cfg.Interval
}

func (e *Engine) scheduleDue(ctx context.Context) {
	targets, err := e.store.ListTargets(ctx)
	if err != nil {
		e.logger.Error("listing targets", "err", err)
		return
	}
	now := e.cfg.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range targets {
		if !t.Enabled {
			continue
		}
		if e.cfg.ShardCount > 1 && shardOf(t.ID, e.cfg.ShardCount) != e.cfg.ShardIndex {
			continue
		}
		if e.inFlight[t.ID] {
			continue
		}
		last, ok := e.lastRun[t.ID]
		if ok && now.Sub(last) < e.intervalOf(t) {
			continue
		}
		select {
		case e.jobs <- job{targetID: t.ID}:
		default:
			return // queue full; try again next tick
		}
	}
}

func (e *Engine) worker(ctx context.Context, id int) {
	name := fmt.Sprintf("worker-%d", id)
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-e.jobs:
			t, err := e.getTarget(ctx, j.targetID)
			if err != nil {
				if !errors.Is(err, ErrTargetNotFound) {
					e.logger.Error("loading target", "err", err)
				}
				continue
			}
			if !t.Enabled {
				continue
			}
			e.mu.Lock()
			if e.inFlight[t.ID] {
				e.mu.Unlock()
				continue
			}
			e.inFlight[t.ID] = true
			e.lastRun[t.ID] = e.cfg.Now()
			e.mu.Unlock()

			runCtx, cancel := context.WithTimeout(ctx, e.cfg.RunTimeout)
			runs := e.runTarget(runCtx, t, name, j.force)
			cancel()

			for i := range runs {
				if err := e.store.SaveRun(context.Background(), &runs[i]); err != nil {
					e.logger.Error("saving run", "err", err)
				}
			}

			e.mu.Lock()
			delete(e.inFlight, t.ID)
			e.mu.Unlock()
		}
	}
}

// shardOf maps a target id to its shard.
func shardOf(id string, shards int) int {
	if shards <= 1 {
		return 0
	}
	return int(fnv32a(id) % uint32(shards))
}

func fnv32a(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}
