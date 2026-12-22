package opencode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConsoleClient_QueryBillingInfo_RoundTrip(t *testing.T) {
	billing := loadFixture(t, "seroval_c83b78a61468.txt")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify the cookie made it through.
		c, err := r.Cookie("auth")
		if err != nil || c.Value != "test-cookie-value" {
			t.Errorf("auth cookie missing/wrong: %v %v", c, err)
		}
		// Verify the action ID is in the URL/headers.
		if got := r.URL.Query().Get("id"); got != rpcBillingInfoID {
			t.Errorf("id query = %q, want %s", got, rpcBillingInfoID)
		}
		if got := r.Header.Get("x-server-id"); got != rpcBillingInfoID {
			t.Errorf("x-server-id = %q", got)
		}
		// Verify the args payload includes the workspace ID.
		args := r.URL.Query().Get("args")
		if !strings.Contains(args, "wrk_TEST123") {
			t.Errorf("args missing workspace id: %q", args)
		}
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write(billing)
	}))
	defer server.Close()

	c := NewConsoleClient("test-cookie-value", "auth", "wrk_TEST123")
	c.baseURL = server.URL

	got, err := c.QueryBillingInfo(context.Background())
	if err != nil {
		t.Fatalf("QueryBillingInfo error: %v", err)
	}
	if got.Balance != 0 {
		t.Errorf("Balance = %v, want 0 (fresh acc)", got.Balance)
	}
	if got.ReloadAmount != 20 {
		t.Errorf("ReloadAmount = %v, want 20", got.ReloadAmount)
	}
	if got.ReloadTrigger != 5 {
		t.Errorf("ReloadTrigger = %v, want 5", got.ReloadTrigger)
	}
	if got.HasSubscription {
		t.Error("HasSubscription should be false on this fixture")
	}
}

func TestConsoleClient_AuthError_Surfaces401(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("session expired"))
	}))
	defer server.Close()

	c := NewConsoleClient("expired-cookie", "auth", "wrk_X")
	c.baseURL = server.URL

	_, err := c.QueryBillingInfo(context.Background())
	if err == nil {
		t.Fatal("expected error on 401, got nil")
	}
	authErr, ok := err.(*ConsoleAuthError)
	if !ok {
		t.Fatalf("expected *ConsoleAuthError, got %T: %v", err, err)
	}
	if authErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("StatusCode = %d, want 401", authErr.StatusCode)
	}
}

func TestConsoleClient_RequiresWorkspaceID(t *testing.T) {
	c := NewConsoleClient("v", "auth", "")
	if _, err := c.QueryBillingInfo(context.Background()); err == nil {
		t.Error("expected error when workspace id missing")
	}
}

func TestConsoleClient_RequiresCookie(t *testing.T) {
	c := NewConsoleClient("", "auth", "wrk_X")
	if _, err := c.QueryBillingInfo(context.Background()); err == nil {
		t.Error("expected error when cookie missing")
	}
}

func TestConsoleClient_DiscoverWorkspaceID_FromAuthRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/en/workspace/wrk_DISCOVERED/billing", http.StatusFound)
	}))
	defer server.Close()

	c := NewConsoleClient("test-cookie-value", "auth", "")
	c.baseURL = server.URL

	workspaceID, err := c.DiscoverWorkspaceID(context.Background())
	if err != nil {
		t.Fatalf("DiscoverWorkspaceID error: %v", err)
	}
	if workspaceID != "wrk_DISCOVERED" {
		t.Fatalf("workspaceID = %q, want wrk_DISCOVERED", workspaceID)
	}
}

func TestConsoleClient_DiscoverWorkspaceID_MissingRedirectID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/auth/authorize", http.StatusFound)
	}))
	defer server.Close()

	c := NewConsoleClient("test-cookie-value", "auth", "")
	c.baseURL = server.URL

	if _, err := c.DiscoverWorkspaceID(context.Background()); err == nil {
		t.Fatal("expected missing workspace redirect error")
	}
}

func TestParseGoUsagePageHTML_ZeroUsagePercentIsNotDroppedAsMissing(t *testing.T) {
	html := `<html><script>self.$R=self.$R||[];` +
		`billing.get["wrk_x"]}=$R[1]=$R[2]($R[3]={balance:0,reloadAmount:2000000000,reloadTrigger:500000000});` +
		`rollingUsage:$R[4]={status:"ok",resetInSec:1800,usagePercent:0};` +
		`weeklyUsage:$R[5]={status:"ok",resetInSec:200000,usagePercent:12.5};` +
		`monthlyUsage:$R[6]={status:"ok",resetInSec:900000,usagePercent:0};` +
		`</script></html>`

	subscription, _ := parseGoUsagePageHTML(html)

	if !subscription.RollingUsageOK {
		t.Fatalf("RollingUsageOK = false, want true (usagePercent:0 is a legitimate reading, not a missing field)")
	}
	if subscription.RollingUsagePct != 0 {
		t.Errorf("RollingUsagePct = %v, want 0", subscription.RollingUsagePct)
	}
	if !subscription.WeeklyUsageOK || subscription.WeeklyUsagePct != 12.5 {
		t.Errorf("WeeklyUsageOK/Pct = %v/%v, want true/12.5", subscription.WeeklyUsageOK, subscription.WeeklyUsagePct)
	}
	if !subscription.MonthlyUsageOK {
		t.Fatalf("MonthlyUsageOK = false, want true (usagePercent:0 is a legitimate reading, not a missing field)")
	}
	if subscription.MonthlyUsagePct != 0 {
		t.Errorf("MonthlyUsagePct = %v, want 0", subscription.MonthlyUsagePct)
	}
}

func TestParseGoUsagePageHTML_MissingBlockLeavesUsageOKFalse(t *testing.T) {
	html := `<html><script>self.$R=self.$R||[];` +
		`billing.get["wrk_x"]}=$R[1]=$R[2]($R[3]={balance:0,reloadAmount:0,reloadTrigger:0});` +
		`</script></html>`

	subscription, _ := parseGoUsagePageHTML(html)

	if subscription.RollingUsageOK || subscription.WeeklyUsageOK || subscription.MonthlyUsageOK {
		t.Errorf("expected all *UsageOK flags false when no usage blocks are present, got rolling=%v weekly=%v monthly=%v",
			subscription.RollingUsageOK, subscription.WeeklyUsageOK, subscription.MonthlyUsageOK)
	}
}

// loadFixture reads a captured Seroval response from testdata/.
func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

// queryBillingInfo (action ID c83b78a614689c38...) — the most important
// surface for our tile. Verify each field we care about lands on a Go map.
func TestParseSeroval_BillingInfo(t *testing.T) {
	body := loadFixture(t, "seroval_c83b78a61468.txt")
	parsed, err := ParseSeroval(body)
	if err != nil {
		t.Fatalf("ParseSeroval error: %v", err)
	}
	m, ok := parsed.(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %T: %#v", parsed, parsed)
	}

	// Fields present and zero-valued for a fresh, non-billed account
	// (matches the captured response from the user's account):
	cases := []struct {
		key  string
		want any
	}{
		{"customerID", nil},
		{"paymentMethodID", nil},
		{"paymentMethodLast4", nil},
		{"balance", float64(0)},
		{"reload", nil},
		{"reloadAmount", float64(20)},
		{"reloadAmountMin", float64(10)},
		{"reloadTrigger", float64(5)},
		{"reloadTriggerMin", float64(5)},
		{"monthlyLimit", nil},
		{"monthlyUsage", float64(0)},
		{"subscription", nil},
		{"subscriptionID", nil},
		{"subscriptionPlan", nil},
		{"lite", nil},
		{"liteSubscriptionID", nil},
	}
	for _, tc := range cases {
		got, ok := m[tc.key]
		if !ok {
			t.Errorf("missing key %q in parsed billing info", tc.key)
			continue
		}
		if got != tc.want {
			t.Errorf("%s = %v (%T), want %v", tc.key, got, got, tc.want)
		}
	}

	// The Date field gets normalized to its inner ISO-8601 string.
	if got := m["timeMonthlyUsageUpdated"]; got != "2026-04-30T11:32:46.000Z" {
		t.Errorf("timeMonthlyUsageUpdated = %v, want '2026-04-30T11:32:46.000Z'", got)
	}
}

// queryKeys (action ID c22cd964237b...) — array of key objects with
// inline slot definitions for each entry.
func TestParseSeroval_Keys(t *testing.T) {
	body := loadFixture(t, "seroval_c22cd964237b.txt")
	parsed, err := ParseSeroval(body)
	if err != nil {
		t.Fatalf("ParseSeroval error: %v", err)
	}
	arr, ok := parsed.([]any)
	if !ok {
		t.Fatalf("expected array, got %T", parsed)
	}
	if len(arr) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(arr))
	}
	first := arr[0].(map[string]any)
	if first["name"] != "tete" {
		t.Errorf("first key name = %v, want 'tete'", first["name"])
	}
	if first["timeUsed"] != nil {
		t.Errorf("first key timeUsed = %v, want nil", first["timeUsed"])
	}

	second := arr[1].(map[string]any)
	if second["name"] != "Default API Key" {
		t.Errorf("second key name = %v", second["name"])
	}
	// Date got normalized to a string here.
	if got := second["timeUsed"]; got != "2026-04-30T11:32:46.000Z" {
		t.Errorf("second key timeUsed = %v", got)
	}
	if second["keyDisplay"] != "sk-FAK...0002" {
		t.Errorf("second key keyDisplay = %v", second["keyDisplay"])
	}
}

// queryUsageMonth (action ID 15702f3a12ff...) — POST body returning
// nested {usage: [...], keys: [...]} structure with `!1` shorthand for
// false on the deleted flag.
func TestParseSeroval_UsageMonth(t *testing.T) {
	body := loadFixture(t, "seroval_15702f3a12ff.txt")
	parsed, err := ParseSeroval(body)
	if err != nil {
		t.Fatalf("ParseSeroval error: %v", err)
	}
	m, ok := parsed.(map[string]any)
	if !ok {
		t.Fatalf("expected map, got %T", parsed)
	}

	usage, ok := m["usage"].([]any)
	if !ok {
		t.Fatalf("usage not an array: %T", m["usage"])
	}
	if len(usage) != 2 {
		t.Fatalf("usage entries = %d, want 2", len(usage))
	}
	first := usage[0].(map[string]any)
	if first["model"] != "gpt-5-nano" {
		t.Errorf("first model = %v", first["model"])
	}
	if first["totalCost"] != float64(0) {
		t.Errorf("first totalCost = %v", first["totalCost"])
	}

	keys, ok := m["keys"].([]any)
	if !ok {
		t.Fatalf("keys not an array")
	}
	if len(keys) != 2 {
		t.Fatalf("keys count = %d, want 2", len(keys))
	}
	// `!1` should have decoded to `false`.
	for i, k := range keys {
		km := k.(map[string]any)
		if km["deleted"] != false {
			t.Errorf("keys[%d].deleted = %v, want false", i, km["deleted"])
		}
	}
}

// Malformed wrapper → loud error rather than silent misparse.
func TestParseSeroval_RejectsUnrecognisedWrapper(t *testing.T) {
	cases := [][]byte{
		[]byte(""),
		[]byte("not seroval at all"),
		[]byte(`;0xabc;{"hello":"world"}`), // inner JSON, missing IIFE
		[]byte(`;0xabc;((self.$R={})["server-fn:0"]=[],$R[0]=null)`), // missing the arrow lambda
	}
	for i, body := range cases {
		_, err := ParseSeroval(body)
		if err == nil {
			t.Errorf("case %d: expected error for malformed body", i)
		}
	}
}

// Boolean shorthand: `!0` → true, `!1` → false. Synthetic minimal fixture.
func TestParseSeroval_BooleanShorthand(t *testing.T) {
	body := []byte(`;0x0010;((self.$R=self.$R||{})["server-fn:0"]=[],($R=>$R[0]={a:!0,b:!1,c:0})($R["server-fn:0"]))`)
	parsed, err := ParseSeroval(body)
	if err != nil {
		t.Fatal(err)
	}
	m := parsed.(map[string]any)
	if m["a"] != true {
		t.Errorf("a = %v, want true", m["a"])
	}
	if m["b"] != false {
		t.Errorf("b = %v, want false", m["b"])
	}
	if m["c"] != float64(0) {
		t.Errorf("c = %v, want 0", m["c"])
	}
}

// String escapes inside cookie-style strings shouldn't fool the bare-key
// quoter. Synthetic fixture using a key:value with a comma in the string.
func TestParseSeroval_StringWithCommas(t *testing.T) {
	body := []byte(`;0x0020;((self.$R=self.$R||{})["server-fn:0"]=[],($R=>$R[0]={s:"a,b,c",n:5})($R["server-fn:0"]))`)
	parsed, err := ParseSeroval(body)
	if err != nil {
		t.Fatal(err)
	}
	m := parsed.(map[string]any)
	if m["s"] != "a,b,c" {
		t.Errorf("s = %q, want 'a,b,c'", m["s"])
	}
	if m["n"] != float64(5) {
		t.Errorf("n = %v, want 5", m["n"])
	}
}
