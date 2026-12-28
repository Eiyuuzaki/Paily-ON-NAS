package migrate

import (
	"slices"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
)

// A-21: compare only portable configuration, not observations that can change
// independently on either instance.
func sourceConflicts(src, dst []model.Source) []string {
	conflicts, _ := compareSources(src, dst)
	return conflicts
}

func sponsorConflicts(src, dst []model.Sponsor) []string {
	conflicts, _ := compareSponsors(src, dst)
	return conflicts
}

func cfAccountConflicts(src, dst []model.CFAccount) []string {
	conflicts, _ := compareCFAccounts(src, dst)
	return conflicts
}

// A-21: conflict only on same-ID configuration mismatch, multiple target rows
// sharing an identity, or a single cross-ID row with different portable
// configuration (audit R15/C-06). An equivalent cross-ID row is skipped and
// excluded from insertion by Run; insertRows' OnConflict DoNothing only guards
// identical primary keys.
func compareSources(src, dst []model.Source) (conflicts, skipped []string) {
	existing := make(map[uuid.UUID]model.Source, len(dst))
	identities := make(map[string][]uuid.UUID, len(dst))
	for _, s := range dst {
		existing[s.ID] = s
		key := sourceIdentity(s)
		identities[key] = append(identities[key], s.ID)
	}
	for _, s := range src {
		target, found := existing[s.ID]
		conflict := found && !sameSourceContent(s, target)
		matches := identities[sourceIdentity(s)]
		if len(matches) > 1 {
			conflict = true
		} else if len(matches) == 1 && matches[0] != s.ID {
			if !sameSourceContent(s, existing[matches[0]]) {
				conflict = true
			}
		}
		if conflict {
			conflicts = append(conflicts, s.ID.String())
		} else if found || (len(matches) == 1 && matches[0] != s.ID) {
			skipped = append(skipped, s.ID.String())
		}
	}
	slices.Sort(conflicts)
	slices.Sort(skipped)
	return conflicts, skipped
}

// Recompute derived hashes: legacy targets may not have backfilled them.
func sourceIdentity(s model.Source) string {
	return s.Type + "\x00" + model.ContentHashFor(s.Content)
}

// Cross-ID equivalent rows are skipped like compareSources does: only
// same-ID matching used to be checked, so re-migrating into a target
// that already held the same sponsor/account under a fresh ID inserted
// a duplicate (reaudit3 storage low-8). Equivalence is the full
// portable content — no name-based identity is invented, so two
// genuinely distinct rows that merely share a name still migrate. A
// same-ID row with different content stays a conflict even when an
// equivalent cross-ID row exists: skipping would silently keep the
// differing same-ID configuration.
func compareSponsors(src, dst []model.Sponsor) (conflicts, skipped []string) {
	existing := make(map[uuid.UUID]model.Sponsor, len(dst))
	for _, s := range dst {
		existing[s.ID] = s
	}
	for _, s := range src {
		if target, found := existing[s.ID]; found {
			if !sameSponsorContent(s, target) {
				conflicts = append(conflicts, s.ID.String())
			} else {
				skipped = append(skipped, s.ID.String())
			}
			continue
		}
		for _, target := range dst {
			if sameSponsorContent(s, target) {
				skipped = append(skipped, s.ID.String())
				break
			}
		}
	}
	slices.Sort(conflicts)
	slices.Sort(skipped)
	return conflicts, skipped
}

func compareCFAccounts(src, dst []model.CFAccount) (conflicts, skipped []string) {
	existing := make(map[uuid.UUID]model.CFAccount, len(dst))
	for _, a := range dst {
		existing[a.ID] = a
	}
	for _, a := range src {
		if target, found := existing[a.ID]; found {
			if !sameCFAccountContent(a, target) {
				conflicts = append(conflicts, a.ID.String())
			} else {
				skipped = append(skipped, a.ID.String())
			}
			continue
		}
		// Cross-ID equivalent: skip instead of duplicating (see
		// compareSponsors).
		for _, target := range dst {
			if sameCFAccountContent(a, target) {
				skipped = append(skipped, a.ID.String())
				break
			}
		}
	}
	slices.Sort(conflicts)
	slices.Sort(skipped)
	return conflicts, skipped
}

// defaultedString treats an empty legacy value as the model default, so a
// NULL/” origin or status in either database compares equal to the
// default the other side stored (F12). Explicit values still conflict.
func defaultedString(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func sameSourceContent(a, b model.Source) bool {
	return a.Type == b.Type && a.Identifier == b.Identifier &&
		a.Info == b.Info && a.Content == b.Content &&
		defaultedString(a.Status, "active") == defaultedString(b.Status, "active") &&
		a.IgnoreDead == b.IgnoreDead &&
		defaultedString(a.Origin, "free-list") == defaultedString(b.Origin, "free-list") &&
		a.Priority == b.Priority
}

func sameSponsorContent(a, b model.Sponsor) bool {
	return a.Name == b.Name && a.Text == b.Text &&
		a.FilterExpr == b.FilterExpr && a.Priority == b.Priority
}

func sameCFAccountContent(a, b model.CFAccount) bool {
	return a.Name == b.Name && a.Role == b.Role &&
		a.WorkerURL == b.WorkerURL && a.WorkerName == b.WorkerName &&
		a.Subdomain == b.Subdomain && a.NodeHosts == b.NodeHosts &&
		a.UUID == b.UUID && a.AccountTag == b.AccountTag &&
		a.RepoURL == b.RepoURL && a.Enabled == b.Enabled && a.Note == b.Note
}
