package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
)

type fetchFunc = func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error)

// setup gives the test its own home with the accounts a, b and hidden, and a
// path for the readings.
func setup(t *testing.T) (path string) {
	home := t.TempDir()
	for key, value := range map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, "state"), "PATH": "", "AGENTUSAGE_DETECT_BIN_DIRS": ""} {
		t.Setenv(key, value)
	}
	write(t, config.Path(), `{"auto_detect":false,"accounts":[{"id":"a","provider":"fake"},{"id":"b","provider":"fake"},{"id":"hidden","provider":"fake"}],
		"dashboard":{"providers":[{"account_id":"hidden","enabled":false}]}}`)
	return config.SnapshotsPath()
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// start returns an engine whose accounts are read by fetch, and the IDs it
// was asked for.
func start(t *testing.T, path string, fetch fetchFunc) (*Engine, func() []string) {
	e := New(path, time.Minute)
	t.Cleanup(e.Close)
	var mu sync.Mutex
	var asked []string
	e.provider = func(id string) (core.Provider, bool) {
		return core.Provider{ID: id, Fetch: func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
			mu.Lock()
			asked = append(asked, acct.ID)
			mu.Unlock()
			return fetch(ctx, acct, last)
		}}, id == "fake"
	}
	return e, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := slices.Sorted(slices.Values(asked))
		asked = nil
		return out
	}
}

func reading(left float64, reset time.Time) fetchFunc {
	return func(_ context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
		snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
		snap.Status = core.StatusOK
		snap.SetQuota("quota", "5h", left, reset)
		return snap, nil
	}
}

func get(t *testing.T, e *Engine, id string) core.UsageSnapshot {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	snaps := e.Snapshots(cfg)
	i := slices.IndexFunc(snaps, func(s core.UsageSnapshot) bool { return s.AccountID == id })
	if i < 0 {
		t.Fatalf("no reading for %s in %+v", id, snaps)
	}
	return snaps[i]
}

func TestPollTargets(t *testing.T) {
	e, asked := start(t, setup(t), reading(50, time.Time{}))
	if got := get(t, e, "a"); got.Status != core.StatusUnknown || !got.Timestamp.IsZero() {
		t.Errorf("before the first poll: %+v", got)
	}
	for _, step := range []struct {
		target string
		force  bool
		want   []string
	}{
		{"a", false, []string{"a"}},
		{"", false, []string{"b"}}, // a isn't due
		{"", false, nil},
		{"", true, []string{"a", "b"}},
		{"unknown", true, []string{"a", "b"}},
		{"B", true, []string{"b"}},
		{"hidden", false, []string{"hidden"}},
		{"fake:hidden", true, []string{"hidden"}},
	} {
		if e.Poll(t.Context(), step.target, step.force); !slices.Equal(asked(), step.want) {
			t.Errorf("Poll(%q, %v) didn't ask for %q", step.target, step.force, step.want)
		}
	}
	if got := get(t, e, "hidden"); got.Metrics["quota"].Left() != 50 {
		t.Errorf("hidden = %+v", got)
	}
}

func TestEnginesShareTheFile(t *testing.T) {
	path := setup(t)
	slow := func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
		time.Sleep(50 * time.Millisecond)
		return reading(50, time.Time{})(ctx, acct, last)
	}
	one, askedOne := start(t, path, slow)
	two, askedTwo := start(t, path, slow)
	// Polls that were asked for before another one ended don't repeat it.
	for _, force := range []bool{false, true} {
		var wg sync.WaitGroup
		for _, e := range []*Engine{one, two, one, two} {
			wg.Go(func() { e.Poll(context.Background(), "", force) })
		}
		wg.Wait()
		if got := append(askedOne(), askedTwo()...); len(got) != 2 {
			t.Errorf("force %v: asked for %q", force, got)
		}
	}
	if a, b := get(t, one, "a"), get(t, two, "a"); a.Metrics["quota"].Left() != 50 || !a.Timestamp.Equal(b.Timestamp) {
		t.Errorf("one has %+v, two %+v", a, b)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file: %v, %v", info.Mode(), err)
	}
}

func TestDue(t *testing.T) {
	now := time.Now()
	e := New("", 30*time.Second)
	e.provider = func(id string) (core.Provider, bool) {
		return core.Provider{MinInterval: map[string]time.Duration{"slow": time.Minute}[id]}, true
	}
	for _, tc := range []struct {
		provider  string
		ago       time.Duration
		unchanged int
		reset     time.Duration
		want      bool
	}{
		{"", 29 * time.Second, 0, time.Hour, false},
		{"", 31 * time.Second, 3, time.Hour, true},
		{"", 31 * time.Second, 4, time.Hour, false},
		{"", 61 * time.Second, 4, time.Hour, true},
		{"", 7 * time.Minute, 1000, time.Hour, false},
		{"", 9 * time.Minute, 1000, time.Hour, true},
		{"slow", 31 * time.Second, 0, time.Hour, false},
		{"slow", 61 * time.Second, 0, time.Hour, true},
		{"", 10 * time.Second, 0, -5 * time.Second, true},   // reset since the poll
		{"", 10 * time.Second, 0, -15 * time.Second, false}, // already reset then
	} {
		snap := core.UsageSnapshot{Resets: map[string]time.Time{"quota": now.Add(tc.reset)}}
		if got := e.due(core.AccountConfig{Provider: tc.provider}, poll{now.Add(-tc.ago), tc.unchanged}, snap); got != tc.want {
			t.Errorf("%+v: due = %v", tc, got)
		}
	}
	e.interval = time.Hour
	if e.due(core.AccountConfig{}, poll{now.Add(-30 * time.Minute), 1000}, core.UsageSnapshot{}) {
		t.Error("polls more often than the interval")
	}
}

func TestUnchangedReadingsAreCounted(t *testing.T) {
	left := 50.0
	e, _ := start(t, setup(t), func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
		return reading(left, time.Now())(ctx, acct, last)
	})
	var got []int
	for _, left = range []float64{50, 50, 50, 40, 40} {
		e.Poll(t.Context(), "a", true)
		got = append(got, e.saved.Polls["a"].Unchanged)
	}
	if !slices.Equal(got, []int{0, 1, 2, 0, 1}) {
		t.Errorf("unchanged = %v", got)
	}
}

func TestFailuresKeepTheLastNumbers(t *testing.T) {
	fetch := reading(50, time.Now().Add(time.Hour))
	e, _ := start(t, setup(t), func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
		return fetch(ctx, acct, last)
	})
	poll := func() core.UsageSnapshot {
		e.Poll(t.Context(), "a", true)
		return get(t, e, "a")
	}
	fail := func(status core.Status, message string) fetchFunc {
		return func(_ context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
			snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
			snap.Status, snap.Message, snap.Attributes["pinned"] = status, message, ""
			return snap, errors.New("outage")
		}
	}
	good := poll()
	fetch = fail("", "")
	for range 2 {
		got := poll()
		if got.Status != core.StatusError || got.Message != "outage" || !got.Stale || !got.Timestamp.Equal(good.Timestamp) || got.Metrics["quota"].Left() != 50 || len(got.Resets) != 1 {
			t.Errorf("after a failure: %+v", got)
		}
	}
	fetch = fail(core.StatusLimited, "slow down")
	if got := poll(); got.Status != core.StatusLimited || got.Message != "slow down" || got.Diagnostics["last_error"] != "outage" || got.Metrics["quota"].Left() != 50 {
		t.Errorf("when limited: %+v", got)
	}
	fetch = fail(core.StatusAuth, "sign in")
	if got := poll(); got.Status != core.StatusAuth || got.Stale || len(got.Metrics) != 0 {
		t.Errorf("when signed out: %+v", got)
	}
	fetch = reading(40, time.Time{})
	if got := poll(); got.Status != core.StatusOK || got.Stale || got.Message != "" || got.Metrics["quota"].Left() != 40 {
		t.Errorf("when back: %+v", got)
	}

	// What a failed fetch doesn't know keeps its value; "" clears it.
	snap := core.NewUsageSnapshot("", "")
	snap.Attributes["pinned"] = ""
	failed(&snap, errors.New("x"), core.UsageSnapshot{Metrics: good.Metrics, Attributes: map[string]string{"plan": "pro", "pinned": "x"}})
	if snap.Attributes["plan"] != "pro" || snap.Attributes["pinned"] != "" {
		t.Errorf("attributes = %v", snap.Attributes)
	}
}

func TestUnsupportedProvider(t *testing.T) {
	e, _ := start(t, setup(t), nil)
	write(t, config.Path(), `{"auto_detect":false,"accounts":[{"id":"old","provider":"gone"}]}`)
	e.Poll(t.Context(), "", false)
	if got := get(t, e, "old"); got.Status != core.StatusError || !strings.Contains(got.Message, "gone") {
		t.Errorf("got %+v", got)
	}
}

// Closing lets a fetch finish what it can't abandon, such as renewing a
// sign-in, and doesn't record the ones it stopped as failures.
func TestClose(t *testing.T) {
	path, started := setup(t), make(chan string, 2)
	before, _ := start(t, path, reading(50, time.Time{}))
	before.Poll(t.Context(), "", true)
	waited := false
	// Neither reading is complete, though only b's fetch says so.
	e, asked := start(t, path, func(ctx context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
		snap := core.NewUsageSnapshot("fake", acct.ID)
		started <- acct.ID
		<-ctx.Done()
		if acct.ID == "b" {
			return snap, ctx.Err()
		}
		time.Sleep(50 * time.Millisecond)
		snap.Status, waited = core.StatusOK, true
		return snap, nil
	})
	e.interval = time.Nanosecond // so that both are due
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		<-started
		cancel()
	}()
	e.Run(ctx) // ends with ctx, though the fetches are still running
	e.Close()
	e.Poll(t.Context(), "", true)
	if got := asked(); len(got) != 2 {
		t.Errorf("asked for %q", got)
	}
	after, _ := start(t, path, nil)
	if a, b := get(t, after, "a"), get(t, after, "b"); !waited || a.Metrics["quota"].Left() != 50 || b.Metrics["quota"].Left() != 50 || b.Stale {
		t.Errorf("waited = %v, saved %+v and %+v", waited, a, b)
	}
}

func TestReadingsFile(t *testing.T) {
	path := setup(t)
	e, asked := start(t, path, reading(50, time.Time{}))

	// A file of an older version has no polls, so everything is due, and not
	// always "remaining". A quota that has reset since reads as unused.
	write(t, path, `{"version":1,"snapshots":{"a":{"provider_id":"fake","account_id":"a","timestamp":"2026-01-01T00:00:00Z","status":"OK","metrics":{
		"quota":{"limit":100,"remaining":10,"used":90,"unit":"%","window":"5h"},"week":{"limit":100,"used":80,"unit":"%","window":"7d"}},
		"resets":{"quota":"2026-01-01T01:00:00Z","week":"2100-01-01T00:00:00Z"}}}}`)
	got := get(t, e, "a")
	if q := got.Metrics["quota"]; q.Left() != 100 || q.Used != 0 || q.Window != "5h" || got.Metrics["week"].Left() != 20 || len(got.Resets) != 1 {
		t.Errorf("older file: %+v", got)
	}
	if e.Poll(t.Context(), "", false); len(asked()) != 2 {
		t.Error("the accounts of an older file weren't due")
	}

	// Damage doesn't lose what was read before, and is repaired by a poll.
	write(t, path, `{"snap`)
	if got := get(t, e, "a"); got.Metrics["quota"].Left() != 50 {
		t.Errorf("damaged file: %+v", got)
	}
	e.Poll(t.Context(), "a", true)
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"polls"`) {
		t.Errorf("not repaired: %s", data)
	}
	// A poll in the future means the clock was set back.
	asked()
	write(t, path, `{"polls":{"a":{"at":"2100-01-01T00:00:00Z"},"b":{"at":"2100-01-01T00:00:00Z"}}}`)
	if e.Poll(t.Context(), "", false); len(asked()) != 2 {
		t.Error("waits for the clock to catch up")
	}

	// Without a file, or a place to write it, readings stay in memory.
	write(t, filepath.Join(filepath.Dir(path), "file"), "")
	for _, path := range []string{"", filepath.Join(filepath.Dir(path), "file", "x.json")} {
		e, asked := start(t, path, reading(30, time.Time{}))
		for range 2 {
			e.Poll(t.Context(), "", false)
		}
		if got := get(t, e, "a"); got.Metrics["quota"].Left() != 30 || len(asked()) != 2 {
			t.Errorf("path %q: %+v", path, got)
		}
	}
	// A file that can't be replaced doesn't come back over a newer reading.
	if dir := filepath.Dir(path); os.Getuid() != 0 {
		fetch := reading(20, time.Time{})
		e, _ := start(t, path, func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
			return fetch(ctx, acct, last)
		})
		e.Poll(t.Context(), "a", true)
		fetch = reading(10, time.Time{})
		_ = os.Chmod(dir, 0o500)
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if e.Poll(t.Context(), "a", true); get(t, e, "a").Metrics["quota"].Left() != 10 {
			t.Errorf("read-only folder: %+v", get(t, e, "a"))
		}
	}
	// Settings that can't be read stop polling instead of changing accounts.
	write(t, config.Path(), `{"accounts`)
	if e.Poll(t.Context(), "", true); len(asked()) != 0 {
		t.Error("polled with unreadable settings")
	}
}

// A new process that never loaded a damaged snapshots.json must not replace it
// with only the accounts it just fetched (or an empty write after Close).
func TestCorruptFileIsNotReplacedFromEmpty(t *testing.T) {
	path := setup(t)
	seed, _ := start(t, path, reading(50, time.Time{}))
	seed.Poll(t.Context(), "", true)
	before, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(before), `"b"`) {
		t.Fatalf("seed: %s, %v", before, err)
	}
	write(t, path, `{"snap`)

	fresh, asked := start(t, path, reading(10, time.Time{}))
	fresh.Poll(t.Context(), "a", true)
	if got := asked(); len(got) != 0 {
		t.Errorf("polled over a damaged file: %q", got)
	}
	if data, _ := os.ReadFile(path); string(data) != `{"snap` {
		t.Errorf("damaged file was replaced: %s", data)
	}
	// The process that already held a good copy can still rewrite it.
	seed.Poll(t.Context(), "a", true)
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"polls"`) || !strings.Contains(string(data), `"b"`) {
		t.Errorf("same-process repair lost accounts: %s", data)
	}
}

// Without the file lock, two engines can each load, mutate, and write; the
// later write drops whatever the earlier one added. Prefer skipping the poll.
func TestPollSkipsWithoutLock(t *testing.T) {
	path := setup(t)
	seed, _ := start(t, path, reading(50, time.Time{}))
	seed.Poll(t.Context(), "", true)

	lock, err := core.Lock(t.Context(), path+".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	old := lockWait
	lockWait = 40 * time.Millisecond
	t.Cleanup(func() { lockWait = old })

	blocked, asked := start(t, path, reading(10, time.Time{}))
	blocked.Poll(t.Context(), "a", true)
	if got := asked(); len(got) != 0 {
		t.Errorf("polled without the lock: %q", got)
	}
	if got := get(t, seed, "a"); got.Metrics["quota"].Left() != 50 {
		t.Errorf("holder's reading changed: %+v", got)
	}
}

func TestNilMapsDoNotCrash(t *testing.T) {
	path := setup(t)
	write(t, path, `{"version":1,"snapshots":null,"polls":null}`)
	e, asked := start(t, path, reading(50, time.Time{}))
	e.Poll(t.Context(), "a", true)
	if got := asked(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("asked for %q", got)
	}
	if got := get(t, e, "a"); got.Metrics["quota"].Left() != 50 {
		t.Errorf("got %+v", got)
	}

	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	write(t, path, `{"version":1,"snapshots":{"a":{"provider_id":"fake","account_id":"a","status":"OK","metrics":null,"resets":{"quota":"`+past+`"}}},"polls":{}}`)
	view, _ := start(t, path, nil)
	if got := get(t, view, "a"); got.Metrics["quota"].Left() != 100 || len(got.Resets) != 0 {
		t.Errorf("nil metrics roll-over: %+v", got)
	}
}

func TestDetectedAccountsAreSaved(t *testing.T) {
	e, _ := start(t, setup(t), reading(50, time.Time{}))
	write(t, config.Path(), `{"accounts":[{"id":"codex-manual","provider":"codex"}]}`)
	for _, box := range []string{"manual", "work"} {
		write(t, filepath.Join(os.Getenv("HOME"), ".codex-containers", box, ".codex", "auth.json"), "{}")
	}
	var saved []string
	for range 2 {
		e.Poll(t.Context(), "", false)
		data, _ := os.ReadFile(config.Path())
		info, _ := os.Stat(config.Path())
		saved = append(saved, info.ModTime().String()+string(data))
	}
	cfg, err := config.Load()
	if err != nil || len(cfg.AutoDetectedAccounts) != 1 || cfg.AutoDetectedAccounts[0].ID != "codex-work" || len(cfg.Accounts) != 1 {
		t.Errorf("saved %+v, %v", cfg, err)
	}
	if saved[0] != saved[1] {
		t.Error("saved again without a change")
	}
}

// A service often has another PATH than a shell. The two must not keep
// replacing what the other one saved.
func TestDetectionSettlesBetweenProcesses(t *testing.T) {
	path, home := setup(t), os.Getenv("HOME")
	write(t, config.Path(), "{}")
	for _, tool := range []string{"shell", "service"} {
		write(t, filepath.Join(home, tool, "agy"), "#!/bin/sh")
		if err := os.Chmod(filepath.Join(home, tool, "agy"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shell, _ := start(t, path, reading(50, time.Time{}))
	service, _ := start(t, path, reading(50, time.Time{}))
	saves, last := 0, ""
	for range 3 {
		for dir, e := range map[string]*Engine{"shell": shell, "service": service} {
			t.Setenv("PATH", filepath.Join(home, dir))
			e.Poll(t.Context(), "", false)
			if data, _ := os.ReadFile(config.Path()); string(data) != last {
				saves, last = saves+1, string(data)
			}
		}
	}
	if saves != 2 || !strings.Contains(last, `"binary"`) {
		t.Errorf("%d saves, last %s", saves, last)
	}
}
