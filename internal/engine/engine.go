// Package engine polls the providers and keeps the latest reading of every
// account in snapshots.json. Every dashboard and the background service run
// one; they share the file, and its lock makes sure an account isn't polled
// twice.
package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/providers"
)

// lockWait is how long a poll waits for snapshots.json.lock. Tests shorten it.
var lockWait = 30 * time.Second

type Engine struct {
	path     string
	interval time.Duration
	provider func(id string) (core.Provider, bool)

	ctx    context.Context // ends with Close
	cancel context.CancelFunc
	polls  sync.WaitGroup
	pollMu sync.Mutex // held for the whole of a poll

	detected []byte // the accounts saveDetected saw last

	mu     sync.Mutex // guards the fields below
	saved  state
	dirty  bool // saved is newer than the file: a poll is running, or didn't write it
	loaded bool // saved came from a successful read (or an absent file)
}

// state is snapshots.json.
type state struct {
	Version   int                           `json:"version"`
	UpdatedAt time.Time                     `json:"updated_at"`
	Snapshots map[string]core.UsageSnapshot `json:"snapshots"`
	Polls     map[string]poll               `json:"polls"`
}

// poll is what decides when an account is polled again.
type poll struct {
	At        time.Time `json:"at"`        // when the last one ended
	Unchanged int       `json:"unchanged"` // how many in a row brought nothing new
}

func emptyState() state {
	return state{Version: 1, Snapshots: map[string]core.UsageSnapshot{}, Polls: map[string]poll{}}
}

// New returns an engine that polls each account about every interval, and less
// often while nothing changes. An empty path keeps the readings in memory.
func New(path string, interval time.Duration) *Engine {
	e := &Engine{path: path, interval: max(interval, time.Second), provider: providers.Get, saved: emptyState()}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	return e
}

// Close stops polling. It waits for sign-ins that are being renewed, which
// would otherwise be lost.
func (e *Engine) Close() {
	e.mu.Lock()
	e.cancel()
	e.mu.Unlock()
	e.polls.Wait()
}

// Run polls the accounts that are due until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	for ctx.Err() == nil {
		e.Poll(ctx, "", false)
		select {
		case <-ctx.Done():
		case <-time.After(min(e.interval, 5*time.Second)):
		}
	}
}

// Poll polls one account, by ID or "provider:ID", or all that aren't hidden
// when there is no such account. Without force, only those that are due. It
// returns when they are done, or with ctx, which doesn't stop them.
func (e *Engine) Poll(ctx context.Context, target string, force bool) {
	asked, done := time.Now(), make(chan struct{})
	e.mu.Lock()
	if e.ctx.Err() != nil {
		e.mu.Unlock()
		return
	}
	e.polls.Go(func() {
		defer close(done)
		e.poll(asked, target, force)
	})
	e.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (e *Engine) poll(asked time.Time, target string, force bool) {
	e.pollMu.Lock()
	defer e.pollMu.Unlock()
	heldLock := false
	if e.path != "" {
		// Without the lock, another engine can load, mutate, and write the same
		// file; the later write would drop whatever the earlier one added.
		// Skip when a live holder keeps the lock. If the lock file itself can't
		// be created, keep readings in memory — the write below will fail.
		ctx, cancel := context.WithTimeout(e.ctx, lockWait)
		defer cancel()
		lock, err := core.Lock(ctx, e.path+".lock")
		switch {
		case err == nil:
			defer lock.Close()
			heldLock = true
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			log.Printf("not polling: %v", err)
			return
		default:
			log.Printf("polling without lock: %v", err)
		}
	}
	cfg, err := config.Load()
	if err != nil || e.ctx.Err() != nil {
		log.Printf("not polling: %v", cmp.Or(err, e.ctx.Err()))
		return
	}
	accounts := providers.Accounts(cfg)
	if cfg.AutoDetect {
		e.saveDetected(cfg, accounts)
	}
	named := slices.IndexFunc(accounts, func(a core.AccountConfig) bool {
		return strings.EqualFold(a.ID, target) || a.Provider+":"+a.ID == target
	})

	e.mu.Lock()
	// A damaged file must not be replaced from empty memory: a new process
	// that never loaded would wipe every account it did not just fetch.
	// A process that already holds a good copy may poll and rewrite it.
	if err := e.load(); err != nil && !e.loaded && !e.dirty {
		e.mu.Unlock()
		return
	}
	var fetches sync.WaitGroup
	for i, acct := range accounts {
		if named >= 0 && i != named || named < 0 && cfg.Hidden(acct.ID) {
			continue
		}
		last, previous := e.saved.Polls[acct.ID], e.saved.Snapshots[acct.ID]
		if last.At.After(time.Now()) {
			last = poll{} // the clock was set back
		}
		// Another poll may have done this since it was asked for.
		if last.At.After(asked) || !force && !e.due(acct, last, previous) {
			continue
		}
		e.dirty = true
		fetches.Go(func() { e.fetch(acct, last, previous) })
	}
	changed := e.dirty
	e.mu.Unlock()
	fetches.Wait()
	if !changed || e.path == "" {
		return
	}
	// Never rewrite the shared file without the lock: a peer may have written
	// newer accounts while we fetched unlocked (unwritable lock path). Leave
	// dirty set so the next locked poll still treats memory as newer.
	if e.path != "" && !heldLock {
		log.Printf("not saving %s: no lock", e.path)
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	e.saved.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(e.saved, "", "  ")
	if err == nil {
		err = core.WriteFileAtomic(e.path, append(data, '\n'))
	}
	if e.dirty = err != nil; err != nil {
		log.Printf("saving %s: %v", e.path, err)
	}
}

// due reports whether it is time to poll an account again: when a quota has
// reset, or else after an interval that grows while nothing changes.
func (e *Engine) due(acct core.AccountConfig, last poll, snap core.UsageSnapshot) bool {
	provider, _ := e.provider(acct.Provider)
	interval := max(e.interval, provider.MinInterval)
	interval = max(interval, min(interval<<min(last.Unchanged/4, 10), 8*time.Minute))
	now := time.Now()
	for _, reset := range snap.Resets {
		if reset.After(last.At) && !reset.After(now) {
			return true
		}
	}
	return now.Sub(last.At) >= interval
}

// fetch reads one account and stores the result.
func (e *Engine) fetch(acct core.AccountConfig, last poll, previous core.UsageSnapshot) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(e.ctx, 8*time.Second)
	defer cancel()
	snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
	provider, ok := e.provider(acct.Provider)
	if ok {
		var err error
		snap, err = provider.Fetch(ctx, acct, previous)
		if e.ctx.Err() != nil {
			return // cut short by Close, so parts may be missing even without an error
		}
		if err != nil {
			failed(&snap, err, previous)
		}
	} else {
		snap.Status, snap.Message = core.StatusError, "unsupported provider "+acct.Provider
	}
	core.Tracef("polled %s in %s: %s %s", acct.ID, time.Since(started).Round(time.Millisecond), snap.Status, snap.Diagnostics["last_error"])

	if last.Unchanged++; snap.Status != previous.Status || !reflect.DeepEqual(snap.Metrics, previous.Metrics) {
		last.Unchanged = 0
	}
	last.At = time.Now().UTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.saved.Snapshots[acct.ID], e.saved.Polls[acct.ID] = snap, last
}

// failed completes the reading of a failed fetch. The last good numbers stay
// on show, except when the account has to sign in again.
func failed(snap *core.UsageSnapshot, err error, previous core.UsageSnapshot) {
	snap.Status = cmp.Or(snap.Status, core.StatusError)
	snap.Message = cmp.Or(snap.Message, err.Error())
	snap.Diagnostics["last_error"] = err.Error()
	if snap.Status == core.StatusAuth || len(previous.Metrics) == 0 {
		return
	}
	snap.Metrics, snap.Resets, snap.Timestamp, snap.Stale = previous.Metrics, previous.Resets, previous.Timestamp, true
	for key, value := range previous.Attributes {
		if _, ok := snap.Attributes[key]; !ok {
			snap.Attributes[key] = value
		}
	}
}

// load reads the file, unless what is in memory is newer. It returns an error
// when the file exists but cannot be read or parsed, so a virgin engine does
// not replace it. A path that isn't a file at all is treated as empty.
func (e *Engine) load() error {
	if e.dirty {
		return nil
	}
	fresh := emptyState()
	if e.path != "" {
		data, err := os.ReadFile(e.path)
		if err == nil {
			err = json.Unmarshal(data, &fresh)
		}
		if err != nil && !os.IsNotExist(err) {
			log.Printf("reading %s: %v", e.path, err)
			if info, statErr := os.Stat(e.path); statErr == nil && !info.IsDir() {
				return err
			}
			fresh = emptyState()
		}
		// JSON null clears a map that emptyState allocated.
		if fresh.Snapshots == nil {
			fresh.Snapshots = map[string]core.UsageSnapshot{}
		}
		if fresh.Polls == nil {
			fresh.Polls = map[string]poll{}
		}
	}
	e.saved = fresh
	e.loaded = true
	return nil
}

// Snapshots returns the latest reading of every account, hidden ones too, in
// the order of providers.Accounts. Those without one yet are UNKNOWN.
func (e *Engine) Snapshots(cfg config.Config) []core.UsageSnapshot {
	accounts := providers.Accounts(cfg)
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.load()
	out := make([]core.UsageSnapshot, 0, len(accounts))
	for _, acct := range accounts {
		snap, ok := e.saved.Snapshots[acct.ID]
		if !ok {
			snap = core.UsageSnapshot{ProviderID: acct.Provider, AccountID: acct.ID, Status: core.StatusUnknown}
		}
		out = append(out, rollOver(snap, time.Now()))
	}
	return out
}

// rollOver shows quotas that have reset since they were read as unused.
func rollOver(snap core.UsageSnapshot, now time.Time) core.UsageSnapshot {
	resets := snap.Resets
	snap.Metrics, snap.Resets = maps.Clone(snap.Metrics), maps.Clone(resets)
	if snap.Metrics == nil {
		snap.Metrics = map[string]core.Metric{}
	}
	for key, reset := range resets {
		if !reset.After(now) {
			snap.SetQuota(key, snap.Metrics[key].Window, 100, time.Time{})
			delete(snap.Resets, key)
		}
	}
	return snap
}

// saveDetected keeps the detected accounts in the settings, for when the user
// turns auto-detection off. It does so when they change, not when the file
// differs: a process with another PATH may find others, and save those.
func (e *Engine) saveDetected(cfg config.Config, accounts []core.AccountConfig) {
	detected := slices.DeleteFunc(slices.Clone(accounts), func(found core.AccountConfig) bool {
		return slices.ContainsFunc(cfg.Accounts, func(a core.AccountConfig) bool { return a.ID == found.ID })
	})
	old, _ := json.Marshal(cfg.AutoDetectedAccounts)
	now, _ := json.Marshal(detected)
	if bytes.Equal(now, e.detected) {
		return
	}
	e.detected = now
	if len(detected)+len(cfg.AutoDetectedAccounts) == 0 || bytes.Equal(old, now) {
		return
	}
	if err := config.Modify(func(c *config.Config) { c.AutoDetectedAccounts = detected }); err != nil {
		log.Printf("saving the detected accounts: %v", err)
	}
}
