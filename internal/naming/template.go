package naming

import (
	"fmt"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/filter"
)

// ValidateTemplate checks a populated sample so non-string and empty results
// cannot pass config validation through EvalString's formatting fallback.
func ValidateTemplate(tpl string) error {
	env := namingEnv{
		Node: nodeFields{
			Region:         "HK",
			RegionFlag:     flagFor("HK"),
			Grade:          "S",
			Confidence:     "high",
			Score:          0.9,
			Seq:            "01",
			Server:         "sample.example",
			Protocol:       "vless",
			Alive:          true,
			Streaming:      map[string]bool{"Netflix": true},
			Sponsor:        "sample",
			SourcePriority: 1,
			EntryRegion:    "HK",
			EntryFlag:      flagFor("HK"),
			Speed:          "18M",
			EntryKind:      "",
		},
		UnlockFlags: "Netflix",
		FilterMode:  "mark",
	}
	name, err := filter.EvalStringStrict(tpl, env)
	if err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("template returned an empty string")
	}
	return nil
}
