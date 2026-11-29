package registry

// Discovery documents are handed to peers that may be granted nothing at all,
// and the ordering of the advertised skills is part of the contract: a stable
// list keeps peer-side diffs meaningful. These cases pin the empty document and
// the tie-break inside one kind.

import "testing"

func TestAgentCardRendersWithoutARegistry(t *testing.T) {
	card := AgentCard(nil, "https://hub.test", "1.0.0", "0.3.0")
	if card.URL != "https://hub.test" || card.Version != "1.0.0" || card.ProtocolVersion != "0.3.0" {
		t.Fatalf("card = %+v", card)
	}
	if len(card.Skills) != 0 {
		t.Fatalf("skills = %+v, want none", card.Skills)
	}
	// A card without records has no totals to report, so the field stays absent
	// rather than claiming zero of everything.
	if card.Metadata != nil {
		t.Fatalf("metadata = %+v, want nil", card.Metadata)
	}
}

func TestAgentCardOfRendersNothingForNilEntries(t *testing.T) {
	// The caller passed a counts map anyway; it must not be echoed for a card
	// that advertises nothing, or a peer would read a total with no skills.
	card := AgentCardOf(nil, map[string]int{"agent": 3}, 3, "https://hub.test", "1.0.0", "0.3.0")
	if len(card.Skills) != 0 {
		t.Fatalf("skills = %+v, want none", card.Skills)
	}
	if card.Metadata != nil {
		t.Fatalf("metadata = %+v, want nil", card.Metadata)
	}
}

func TestAgentCardOfSortsByNameWithinAKind(t *testing.T) {
	card := AgentCardOf([]*Entry{
		{ID: "2", Kind: KindSkill, Name: "beta"},
		{ID: "1", Kind: KindSkill, Name: "alpha"},
	}, nil, 0, "https://hub.test", "1.0.0", "0.3.0")
	if len(card.Skills) != 2 || card.Skills[0].Name != "alpha" || card.Skills[1].Name != "beta" {
		t.Fatalf("skills = %+v, want alpha before beta", card.Skills)
	}
}
