package protocol

import (
	"testing"
	"time"
)

func TestUsageEventNormalizeAndValidate(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	valid := UsageEvent{
		Harness:         "AGY-CLI",
		HostID:          "nixos-workstation",
		SessionID:       "00000000-0000-4000-8000-000000000001",
		StepID:          "1",
		Timestamp:       now.Add(-time.Minute),
		Model:           "Gemini-4-Neon-XHigh",
		Project:         "/home/alice/projects/example-repo/",
		InputTokens:     10452,
		CacheReadTokens: 500,
		OutputTokens:    566,
	}
	if err := valid.NormalizeAndValidate(now); err != nil {
		t.Fatalf("expected valid event, got error: %v", err)
	}
	if valid.Harness != "agy-cli" {
		t.Fatalf("expected lowercased harness, got %q", valid.Harness)
	}
	if valid.Model != "gemini-4-neon-xhigh" {
		t.Fatalf("expected lowercased model, got %q", valid.Model)
	}
	if valid.Project != "example-repo" {
		t.Fatalf("expected basename project, got %q", valid.Project)
	}
	if valid.StepType != "PLANNER_RESPONSE" {
		t.Fatalf("expected default step type, got %q", valid.StepType)
	}

	// Reject negative tokens.
	badNeg := valid
	badNeg.OutputTokens = -1
	if err := badNeg.NormalizeAndValidate(now); err == nil {
		t.Fatal("expected error for negative output tokens")
	}

	// Reject all-zero tokens.
	badZero := valid
	badZero.InputTokens = 0
	badZero.CacheReadTokens = 0
	badZero.OutputTokens = 0
	if err := badZero.NormalizeAndValidate(now); err == nil {
		t.Fatal("expected error for zero-token event")
	}

	// Reject future timestamp > 24h.
	badFuture := valid
	badFuture.Timestamp = now.Add(48 * time.Hour)
	if err := badFuture.NormalizeAndValidate(now); err == nil {
		t.Fatal("expected error for far-future timestamp")
	}

	// Reject malformed harness containing spaces/shell chars.
	badHarness := valid
	badHarness.Harness = "agy; rm -rf /"
	if err := badHarness.NormalizeAndValidate(now); err == nil {
		t.Fatal("expected error for invalid harness")
	}
}

func TestSanitizeProjectName(t *testing.T) {
	cases := map[string]string{
		"/home/user/code/my-repo":          "my-repo",
		"file:///Users/dev/project_1/":     "project_1",
		`C:\Users\dev\work\token-ledger\`:  "token-ledger",
		"..":                               "",
		"/":                                "",
		"plain-name":                       "plain-name",
		"repo$with;bad/leaf_name!@#":       "leaf_name",
	}
	for in, want := range cases {
		if got := SanitizeProjectName(in); got != want {
			t.Errorf("SanitizeProjectName(%q) = %q, want %q", in, got, want)
		}
	}
}
