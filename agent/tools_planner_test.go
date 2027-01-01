package agent

import (
	"slices"
	"testing"
)

func TestPlannerToolsIncludesListAssets(t *testing.T) {
	ts := NewToolSet(nil, "planner")
	found := false
	for _, tool := range ts.PlannerTools() {
		if tool.Name() == "list_assets" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("PlannerTools() is missing list_assets")
	}

	seedFound := false
	for _, seed := range BuiltinToolSeeds() {
		if seed.Key == "list_assets" {
			seedFound = slices.Contains(seed.Agents, "planner")
			break
		}
	}
	if !seedFound {
		t.Fatal("BuiltinToolSeeds() for list_assets does not include planner")
	}
}
