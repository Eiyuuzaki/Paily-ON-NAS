package checker

import "testing"

func TestUnanimousGeoIPCountryRequiresEveryAddressToVote(t *testing.T) {
	country, agrees := unanimousGeoIPCountry(
		[]string{"192.0.2.1", "192.0.2.2"},
		map[string]string{"192.0.2.1": "HK"},
	)
	if agrees || country != "" {
		t.Fatalf("country, agrees = %q, %v; want empty, false", country, agrees)
	}
}

func TestUnanimousGeoIPCountryAcceptsMatchingVotes(t *testing.T) {
	country, agrees := unanimousGeoIPCountry(
		[]string{"192.0.2.1", "192.0.2.2"},
		map[string]string{"192.0.2.1": "HK", "192.0.2.2": "HK"},
	)
	if !agrees || country != "HK" {
		t.Fatalf("country, agrees = %q, %v; want HK, true", country, agrees)
	}
}
