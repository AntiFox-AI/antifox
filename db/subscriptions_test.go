package db

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestNormalizeAssetSubscriptionInputStrictValidation(t *testing.T) {
	zero := 0
	in, err := NormalizeAssetSubscriptionInput(AssetSubscriptionInput{
		Name: "asset feed", Plugin: "custom", Config: json.RawMessage(`{"token":"x"}`),
		TaskParams: json.RawMessage(`{"goal":"{{asset}}"}`), MaxTasksPerRun: &zero, MaxRetries: &zero,
	})
	if err != nil {
		t.Fatalf("valid explicit zero values rejected: %v", err)
	}
	if in.IntervalSeconds == nil || *in.IntervalSeconds != 86400 || in.MaxTasksPerRun == nil || *in.MaxTasksPerRun != 0 || in.MaxRetries == nil || *in.MaxRetries != 0 {
		t.Fatalf("defaults/explicit zero not preserved: %+v", in)
	}
	cases := []AssetSubscriptionInput{
		{Name: "", Plugin: "p"},
		{Name: strings.Repeat("界", 121), Plugin: "p"},
		{Name: "ok", Plugin: ""},
		{Name: "ok", Plugin: "p", Config: json.RawMessage(`[]`)},
		{Name: "ok", Plugin: "p", Config: json.RawMessage(`null`)},
	}
	for i, tc := range cases {
		if _, err := NormalizeAssetSubscriptionInput(tc); err == nil || !errors.Is(err, ErrAssetSubscriptionInvalid) {
			t.Errorf("case %d expected wrapped invalid error, got %v", i, err)
		}
	}
	badInterval := 0
	if _, err := NormalizeAssetSubscriptionInput(AssetSubscriptionInput{Name: "ok", Plugin: "p", IntervalSeconds: &badInterval}); err == nil {
		t.Fatal("interval 0 accepted")
	}
	badMax := 101
	if _, err := NormalizeAssetSubscriptionInput(AssetSubscriptionInput{Name: "ok", Plugin: "p", MaxTasksPerRun: &badMax}); err == nil {
		t.Fatal("max tasks 101 accepted")
	}
	badRetries := 11
	if _, err := NormalizeAssetSubscriptionInput(AssetSubscriptionInput{Name: "ok", Plugin: "p", MaxRetries: &badRetries}); err == nil {
		t.Fatal("max retries 11 accepted")
	}
}

func TestAssetSubscriptionSchemaIncludesIsolationAndLeases(t *testing.T) {
	for _, needle := range []string{"REFERENCES spaces(id) ON DELETE CASCADE", "UNIQUE(subscription_id,asset_id)", "UNIQUE(subscription_id,asset_key)", "claim_token", "lease_until"} {
		if !strings.Contains(assetSubscriptionSchemaSQL, needle) {
			t.Errorf("schema missing %q", needle)
		}
	}
}
