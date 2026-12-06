package entryip

import "fmt"

// cfProbePrefixes are the Cloudflare anycast /16s worth probing from a mainland
// line. Taken from the user's own weekly_optimize.py (PREFIXES), which validated
// them empirically: on 2026-12-06 a full sweep of these 16 prefixes produced 613
// HKG landers.
var cfProbePrefixes = []string{
	"104.16", "104.17", "104.18", "104.19", "104.20", "104.21",
	"104.22", "104.23", "104.24", "104.25", "104.26", "104.27",
	"172.64", "172.65", "172.66", "172.67",
}

// PrefixCandidates expands cfProbePrefixes into concrete probe targets: exactly
// two addresses per /24, the .0 and the .1.
//
// Why .0 and .1 and nothing else: measured 2026-12-06 on this line, a .0/.1 sweep
// of 8192 addresses returned 613 HKG landers and every single one ended in .0
// (306) or .1 (307). A uniform sample across the same prefixes found 46 HKG from
// 3000 probes — 1.5% against 7.5%, a 5x difference from the address choice alone.
// Cloudflare's anycast does not treat these as network/broadcast addresses; each
// is an independent edge node, and the colo is not consistent between .0 and .1 of
// the same /24 (104.21.82.0 slow while .1 fast, 2026-11-21).
//
// The set is deliberately unranked: which /24 lands where moves with routing, so
// ordering it by yesterday's result would bias the sample.
func PrefixCandidates() []string {
	out := make([]string, 0, len(cfProbePrefixes)*256*2)
	for _, p := range cfProbePrefixes {
		for c := 0; c < 256; c++ {
			base := fmt.Sprintf("%s.%d", p, c)
			out = append(out, base+".0", base+".1")
		}
	}
	return out
}
