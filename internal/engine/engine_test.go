package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nurulislamz/agentusage/internal/config"
	"github.com/nurulislamz/agentusage/internal/core"
	"github.com/nurulislamz/agentusage/internal/testutil"
)

type fetchFunc = func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error)

// setup gives the test its own home with the accounts a, b and hidden, and a
// path for the readings.
func setup(t *testing.T) (path string) {
	testutil.Home(t)
	testutil.Write(t, `{"auto_detect":false,"accounts":[{"id":"a","provider":"fake"},{"id":"b","provider":"fake"},{"id":"hidden","provider":"fake"}],
		"dashboard":{"providers":[{"account_id":"hidden","enabled":false}]}}`, config.Path())
	return config.SnapshotsPath()
}

// testEngine reads its accounts with fetch, which can be changed between polls.
type testEngine struct {
	*Engine
	fetch fetchFunc
	mu    sync.Mutex
	ids   []string
}

func start(t *testing.T, path string, fetch fetchFunc) *testEngine {
	e := &testEngine{Engine: New(path, time.Minute), fetch: fetch}
	t.Cleanup(e.Close)
	e.provider = func(id string) (core.Provider, bool) {
		return core.Provider{ID: id, Fetch: func(ctx context.Context, acct core.AccountConfig, last core.UsageSnapshot) (core.UsageSnapshot, error) {
			e.mu.Lock()
			e.ids = append(e.ids, acct.ID)
			e.mu.Unlock()
			return e.fetch(ctx, acct, last)
		}}, id == "fake"
	}
	return e
}

// asked returns the accounts that were read since the last call.
func (e *testEngine) asked() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := slices.Sorted(slices.Values(e.ids))
	e.ids = nil
	return out
}

func reading(left float64, reset time.Time) fetchFunc {
	return func(_ context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
		snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
		snap.Status = core.StatusOK
		snap.SetQuota("quota", "5h", left, reset)
		return snap, nil
	}
}

func failing(status core.Status, message string, err error) fetchFunc {
	return func(_ context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
		snap := core.NewUsageSnapshot(acct.Provider, acct.ID)
		snap.Status, snap.Message = status, message
		return snap, err
	}
}

func get(t *testing.T, e *testEngine, id string) core.UsageSnapshot {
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
	e := start(t, setup(t), reading(50, time.Time{}))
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
		if e.Poll(t.Context(), step.target, step.force); !slices.Equal(e.asked(), step.want) {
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
	one, two := start(t, path, slow), start(t, path, slow)
	// Polls that were asked for before another one ended don't repeat it.
	for _, force := range []bool{false, true} {
		var wg sync.WaitGroup
		for _, e := range []*testEngine{one, two, one, two} {
			wg.Go(func() { e.Poll(context.Background(), "", force) })
		}
		wg.Wait()
		if got := append(one.asked(), two.asked()...); len(got) != 2 {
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
		if got := e.due(core.AccountConfig{Provider: tc.provider}, poll{At: now.Add(-tc.ago), Unchanged: tc.unchanged}, snap); got != tc.want {
			t.Errorf("%+v: due = %v", tc, got)
		}
	}
	e.interval = time.Hour
	if e.due(core.AccountConfig{}, poll{At: now.Add(-30 * time.Minute), Unchanged: 1000}, core.UsageSnapshot{}) {
		t.Error("polls more often than the interval")
	}
}

func TestRateLimitsBackOff(t *testing.T) {
	e := start(t, setup(t), nil)
	acct := core.AccountConfig{ID: "a"}
	for i, tc := range []struct{ asked, want time.Duration }{
		{0, 2 * time.Minute}, {0, 4 * time.Minute}, {30 * time.Minute, 30 * time.Minute}, {5 * time.Hour, time.Hour}, {0, 32 * time.Minute}, {0, time.Hour},
	} {
		e.fetch = failing("", "", fmt.Errorf("usage: %w", &core.RateLimited{Wait: tc.asked}))
		e.Poll(t.Context(), "a", true)
		last := e.saved.Polls["a"]
		if wait := time.Until(last.NotBefore); wait > tc.want || wait < tc.want-5*time.Second {
			t.Errorf("rate limit %d: waits %s, want %s", i+1, wait, tc.want)
		}
		last.At = time.Time{}
		if e.due(acct, last, core.UsageSnapshot{}) {
			t.Errorf("rate limit %d: due", i+1)
		}
	}
	e.fetch = reading(50, time.Time{})
	e.Poll(t.Context(), "a", true)
	if last := e.saved.Polls["a"]; last.Limited != 0 || !last.NotBefore.IsZero() {
		t.Errorf("after a success: %+v", last)
	}
}

func TestUnchangedReadingsAreCounted(t *testing.T) {
	e := start(t, setup(t), nil)
	var got []int
	for _, left := range []float64{50, 50, 50, 40, 40} {
		e.fetch = reading(left, time.Now())
		e.Poll(t.Context(), "a", true)
		got = append(got, e.saved.Polls["a"].Unchanged)
	}
	if !slices.Equal(got, []int{0, 1, 2, 0, 1}) {
		t.Errorf("unchanged = %v", got)
	}
}

func TestFailuresKeepTheLastNumbers(t *testing.T) {
	e, outage := start(t, setup(t), nil), errors.New("outage")
	var good core.UsageSnapshot
	for i, step := range []struct {
		fetch   fetchFunc
		status  core.Status
		message string
		left    float64
		stale   bool
	}{
		{reading(50, time.Now().Add(time.Hour)), core.StatusOK, "", 50, false},
		{failing("", "", outage), core.StatusError, "outage", 50, true},
		{failing("", "", outage), core.StatusError, "outage", 50, true},
		{failing(core.StatusLimited, "slow down", outage), core.StatusLimited, "slow down", 50, true},
		{failing(core.StatusAuth, "sign in", outage), core.StatusAuth, "sign in", 0, false},
		{reading(40, time.Time{}), core.StatusOK, "", 40, false},
	} {
		e.fetch = step.fetch
		e.Poll(t.Context(), "a", true)
		got := get(t, e, "a")
		if i == 0 {
			good = got
		}
		if got.Status != step.status || got.Message != step.message || got.Metrics["quota"].Left() != step.left || got.Stale != step.stale || len(got.Metrics) != 0 != (step.left != 0) {
			t.Errorf("step %d: %+v", i+1, got)
		}
		if step.stale && (!got.Timestamp.Equal(good.Timestamp) || len(got.Resets) != 1 || got.Diagnostics["last_error"] != "outage") {
			t.Errorf("step %d kept %+v", i+1, got)
		}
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
	e := start(t, setup(t), nil)
	testutil.Write(t, `{"auto_detect":false,"accounts":[{"id":"old","provider":"gone"}]}`, config.Path())
	e.Poll(t.Context(), "", false)
	if got := get(t, e, "old"); got.Status != core.StatusError || !strings.Contains(got.Message, "gone") {
		t.Errorf("got %+v", got)
	}
}

// Closing lets a fetch finish what it can't abandon, such as renewing a
// sign-in, and doesn't record the ones it stopped as failures.
func TestClose(t *testing.T) {
	path, started := setup(t), make(chan string, 2)
	before := start(t, path, reading(50, time.Time{}))
	before.Poll(t.Context(), "", true)
	waited := false
	// Neither reading is complete, though only b's fetch says so.
	e := start(t, path, func(ctx context.Context, acct core.AccountConfig, _ core.UsageSnapshot) (core.UsageSnapshot, error) {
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
	if got := e.asked(); len(got) != 2 {
		t.Errorf("asked for %q", got)
	}
	after := start(t, path, nil)
	if a, b := get(t, after, "a"), get(t, after, "b"); !waited || a.Metrics["quota"].Left() != 50 || b.Metrics["quota"].Left() != 50 || b.Stale {
		t.Errorf("waited = %v, saved %+v and %+v", waited, a, b)
	}
}

func TestReadingsFile(t *testing.T) {
	path := setup(t)
	e := start(t, path, reading(50, time.Time{}))

	// A file of an older version has no polls, so everything is due, and not
	// always "remaining". A quota that has reset since reads as unused.
	testutil.Write(t, `{"version":1,"snapshots":{"a":{"provider_id":"fake","account_id":"a","timestamp":"2026-01-01T00:00:00Z","status":"OK","metrics":{
		"quota":{"limit":100,"remaining":10,"used":90,"unit":"%","window":"5h"},"week":{"limit":100,"used":80,"unit":"%","window":"7d"}},
		"resets":{"quota":"2026-01-01T01:00:00Z","week":"2100-01-01T00:00:00Z"}}}}`, path)
	got := get(t, e, "a")
	if q := got.Metrics["quota"]; q.Left() != 100 || q.Used != 0 || q.Window != "5h" || got.Metrics["week"].Left() != 20 || len(got.Resets) != 1 {
		t.Errorf("older file: %+v", got)
	}
	if e.Poll(t.Context(), "", false); len(e.asked()) != 2 {
		t.Error("the accounts of an older file weren't due")
	}

	// Damage doesn't lose what was read before, and is repaired by a poll.
	testutil.Write(t, `{"snap`, path)
	if got := get(t, e, "a"); got.Metrics["quota"].Left() != 50 {
		t.Errorf("damaged file: %+v", got)
	}
	e.Poll(t.Context(), "a", true)
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"polls"`) {
		t.Errorf("not repaired: %s", data)
	}
	// A poll in the future means the clock was set back.
	e.asked()
	testutil.Write(t, `{"polls":{"a":{"at":"2100-01-01T00:00:00Z"},"b":{"at":"2100-01-01T00:00:00Z"}}}`, path)
	if e.Poll(t.Context(), "", false); len(e.asked()) != 2 {
		t.Error("waits for the clock to catch up")
	}

	// Without a file, or a place to write it, readings stay in memory.
	testutil.Write(t, "", filepath.Join(filepath.Dir(path), "file"))
	for _, path := range []string{"", filepath.Join(filepath.Dir(path), "file", "x.json")} {
		e := start(t, path, reading(30, time.Time{}))
		for range 2 {
			e.Poll(t.Context(), "", false)
		}
		if got := get(t, e, "a"); got.Metrics["quota"].Left() != 30 || len(e.asked()) != 2 {
			t.Errorf("path %q: %+v", path, got)
		}
	}
	// A file that can't be replaced doesn't come back over a newer reading.
	if dir := filepath.Dir(path); os.Getuid() != 0 {
		e := start(t, path, reading(20, time.Time{}))
		e.Poll(t.Context(), "a", true)
		e.fetch = reading(10, time.Time{})
		_ = os.Chmod(dir, 0o500)
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if e.Poll(t.Context(), "a", true); get(t, e, "a").Metrics["quota"].Left() != 10 {
			t.Errorf("read-only folder: %+v", get(t, e, "a"))
		}
	}
	// Settings that can't be read stop polling instead of changing accounts.
	testutil.Write(t, `{"accounts`, config.Path())
	if e.Poll(t.Context(), "", true); len(e.asked()) != 0 {
		t.Error("polled with unreadable settings")
	}
}

func TestDetectedAccountsAreSaved(t *testing.T) {
	e := start(t, setup(t), reading(50, time.Time{}))
	testutil.Write(t, `{"accounts":[{"id":"codex-manual","provider":"codex"}]}`, config.Path())
	for _, box := range []string{"manual", "work"} {
		testutil.Write(t, "{}", os.Getenv("HOME"), ".codex-containers", box, ".codex", "auth.json")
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
	testutil.Write(t, "{}", config.Path())
	for _, tool := range []string{"shell", "service"} {
		testutil.Write(t, "#!/bin/sh", home, tool, "agy")
	}
	engines := map[string]*testEngine{"shell": start(t, path, reading(50, time.Time{})), "service": start(t, path, reading(50, time.Time{}))}
	saves, last := 0, ""
	for range 3 {
		for dir, e := range engines {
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
