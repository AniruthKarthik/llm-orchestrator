package core

import (
	"testing"
)

func TestModelPolicyAndDecisionOptionsValidationAndClone(t *testing.T) {
	// ModelRoutingPolicy validation.
	for _, bad := range []ModelRoutingPolicy{
		{Privacy: "public"},
		{Prefer: "random"},
		{MaxLatencyMs: -1},
		{MaxCostPer1kUSD: -0.1},
		{RequiredCapabilities: []string{"teleport"}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected invalid policy error for %+v", bad)
		}
	}
	okPolicy := &ModelRoutingPolicy{
		ConnectionID:         "local-1",
		RequiredCapabilities: []string{"tools", "json"},
		Privacy:              "local_only",
		MaxLatencyMs:         500,
		MaxCostPer1kUSD:      0.01,
		Prefer:               "privacy",
		AllowFallback:        true,
	}
	if err := okPolicy.Validate(); err != nil {
		t.Fatalf("valid policy rejected: %v", err)
	}

	// DecisionSpec validation.
	for _, bad := range []DecisionSpec{
		{Kind: "tristate"},
		{Kind: "bool", Labels: []string{"yes", "no"}},
		{Kind: "enum"},
		{Kind: "enum", Labels: []string{"a", "a"}},
		{Kind: "enum", Labels: []string{"ok", "ABSTAIN"}},
		{Kind: "bool", MinConfidence: 1.5},
		{Kind: "bool", OnInvalid: "ignore"},
		{Kind: "bool", OnDisagree: "guess"},
		{Kind: "bool", Reviewers: []DecisionReviewer{{ID: "empty"}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected invalid decision error for %+v", bad)
		}
	}
	tooManyRev := make([]DecisionReviewer, 9)
	for i := range tooManyRev {
		tooManyRev[i] = DecisionReviewer{AgentID: "a"}
	}
	if err := (&DecisionSpec{Kind: "bool", Reviewers: tooManyRev}).Validate(); err == nil {
		t.Fatal("expected >8 reviewers error")
	}

	orig := &ExecutionOptions{
		ModelPolicy: okPolicy,
		Decision: &DecisionSpec{
			Kind:       "enum",
			Labels:     []string{"billing", "technical"},
			Reviewers:  []DecisionReviewer{{ID: "r1", AgentID: "ag-1"}},
			OnInvalid:  "review",
			OnDisagree: "review",
		},
	}
	if err := orig.Validate(nil); err != nil {
		t.Fatalf("valid ExecutionOptions rejected: %v", err)
	}
	cloned := orig.Clone()
	cloned.ModelPolicy.RequiredCapabilities[0] = "mutated"
	cloned.Decision.Labels[0] = "mutated"
	cloned.Decision.Reviewers[0].ID = "mutated"
	if orig.ModelPolicy.RequiredCapabilities[0] != "tools" || orig.Decision.Labels[0] != "billing" || orig.Decision.Reviewers[0].ID != "r1" {
		t.Fatal("Clone shared slice backing arrays with original")
	}
}
