package harness

import (
	"testing"
	"time"
)

func TestAccountHelpers(t *testing.T) {
	t.Parallel()

	transient := "rate limit reached"
	revoked := "Disabled Claude subscription access. Ask your admin to enable access."
	if !AccountErrorResumable(transient) {
		t.Fatal("transient error is not resumable")
	}
	if AccountErrorResumable(revoked) {
		t.Fatal("revoked error is resumable")
	}
	if got := PreferAccountErrorText(transient, revoked); got != revoked {
		t.Errorf("PreferAccountErrorText() = %q", got)
	}
	// A backend-local permanent phrase not in accessRevokedPhrases must still
	// displace an earlier transient one so it is not scheduled for retry.
	permanent := "invalid_api_key"
	if AccountErrorResumable(permanent) {
		t.Fatal("backend permanent phrase reported as resumable")
	}
	if got := PreferAccountErrorText(transient, permanent); got != permanent {
		t.Errorf("PreferAccountErrorText(transient, permanent) = %q, want %q", got, permanent)
	}
	if got := PreferAccountErrorText(permanent, transient); got != permanent {
		t.Errorf("PreferAccountErrorText(permanent, transient) = %q, want %q", got, permanent)
	}

	first := &RateLimitInfo{Status: "rejected", ResetsAt: 100}
	second := &RateLimitInfo{Status: "rejected", ResetsAt: 200}
	if got := PreferRateLimitReset(first, second); got != second {
		t.Errorf("PreferRateLimitReset() = %p, want %p", got, second)
	}
	want := time.Unix(200, 0).UTC()
	if got := ResumableReset(transient, second); got == nil || !got.Equal(want) {
		t.Errorf("ResumableReset() = %v, want %v", got, want)
	}
}

func TestClaudeWindowLimitMessages(t *testing.T) {
	t.Parallel()

	limit := &RateLimitInfo{Status: "rejected", ResetsAt: 100}
	want := time.Unix(100, 0).UTC()
	for _, msg := range []string{
		"You've hit your 5-hour limit · resets 2:30pm (UTC)",
		"You've hit your weekly limit · resets Dec 28, 2pm (UTC)",
	} {
		if got := (ClaudeHarness{}).AccountErrorText(msg); got != msg {
			t.Errorf("AccountErrorText(%q) = %q", msg, got)
		}
		if got := ResumableReset(msg, limit); got == nil || !got.Equal(want) {
			t.Errorf("ResumableReset(%q) = %v, want %v", msg, got, want)
		}
	}
}
