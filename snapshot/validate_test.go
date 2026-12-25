package snapshot

import (
	"strings"
	"testing"

	"github.com/pjdurden/restake-xray/graph"
)

func validGraph() graph.Graph {
	return graph.Graph{
		Block: 1, Timestamp: 1,
		LRTs: []graph.LRT{
			{Symbol: "A", Restaked: "10", Delegations: []graph.Delegation{{Operator: "op", Amount: "10"}}},
			{Symbol: "B", Restaked: "0"}, // one empty LRT is fine
		},
		Operators: []graph.Operator{{Address: "op", AVSs: []string{"avs"}}},
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(Build(validGraph())); err != nil {
		t.Fatalf("valid snapshot rejected: %v", err)
	}
	cases := []struct {
		name string
		edit func(*graph.Graph)
		want string
	}{
		{"no AVS edges", func(g *graph.Graph) { g.Operators[0].AVSs = nil }, "AVS edges"},
		{"nothing restaked", func(g *graph.Graph) { g.LRTs = g.LRTs[1:] }, "no LRT has any"},
		{"no LRTs", func(g *graph.Graph) { g.LRTs = nil }, "no LRT has any"},
		{"no timestamp", func(g *graph.Graph) { g.Timestamp = 0 }, "timestamp"},
		{"broken invariant", func(g *graph.Graph) { g.LRTs[0].Restaked = "20" }, "invariant"},
	}
	for _, c := range cases {
		g := validGraph()
		c.edit(&g)
		if err := Validate(Build(g)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}
