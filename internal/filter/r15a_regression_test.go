package filter

import "testing"

func TestNewNodeEnvR15A9SortsSourceInputsWithoutMutation(t *testing.T) {
	sourceIDs := []string{"source-2", "source-1"}
	sources := []SourceInfo{
		{ID: "source-2"},
		{ID: "source-1"},
	}

	env := NewNodeEnv(NodeEnvInputs{
		SourceIDs: sourceIDs,
		Sources:   sources,
	})

	if len(env.SourceIDs) != 2 || env.SourceIDs[0] != "source-1" || env.SourceIDs[1] != "source-2" {
		t.Fatalf("SourceIDs = %v, want [source-1 source-2]", env.SourceIDs)
	}
	if len(env.Sources) != 2 || env.Sources[0].ID != "source-1" || env.Sources[1].ID != "source-2" {
		t.Fatalf("Sources = %+v, want source-1 then source-2", env.Sources)
	}
	if sourceIDs[0] != "source-2" || sourceIDs[1] != "source-1" {
		t.Fatalf("SourceIDs input mutated: %v", sourceIDs)
	}
	if sources[0].ID != "source-2" || sources[1].ID != "source-1" {
		t.Fatalf("Sources input mutated: %+v", sources)
	}

	env.SourceIDs[0] = "changed"
	env.Sources[0].ID = "changed"
	if sourceIDs[0] != "source-2" || sources[0].ID != "source-2" {
		t.Fatal("sorted environment slices share backing storage with inputs")
	}
}
