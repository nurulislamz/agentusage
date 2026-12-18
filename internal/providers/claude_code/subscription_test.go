package claude_code

import "testing"

func TestSubscriptionPlan(t *testing.T) {
	tests := []struct {
		name string
		acct accountConfig
		want string
	}{
		{"current pro", accountConfig{OAuthAccount: &oauthAcct{OrganizationType: "claude_pro", BillingType: "stripe_subscription"}}, "pro"},
		{"current max", accountConfig{OAuthAccount: &oauthAcct{OrganizationType: "claude_max"}}, "max"},
		{"billing only", accountConfig{OAuthAccount: &oauthAcct{BillingType: "stripe_subscription"}}, "subscription"},
		{"legacy flag stripe", accountConfig{HasAvailableSubscription: true, OAuthAccount: &oauthAcct{BillingType: "stripe"}}, "pro"},
		{"legacy flag other", accountConfig{HasAvailableSubscription: true}, "subscription"},
		{"api key user", accountConfig{OAuthAccount: &oauthAcct{}}, ""},
		{"empty", accountConfig{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := subscriptionPlan(tt.acct); got != tt.want {
				t.Fatalf("subscriptionPlan() = %q, want %q", got, tt.want)
			}
		})
	}
}
