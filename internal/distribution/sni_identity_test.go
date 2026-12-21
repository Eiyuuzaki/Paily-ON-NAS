package distribution

import "testing"

func TestEgressSNIIdentityIgnoresCase(t *testing.T) {
	upper := egressSNIIdentity("Worker.Example", "HK")
	lower := egressSNIIdentity("worker.example", "HK")
	if upper != lower {
		t.Fatalf("case-varied SNI identities differ: %q != %q", upper, lower)
	}
}

func TestWorkerBreakerSNIMatchIgnoresCase(t *testing.T) {
	workers := map[string]struct{}{
		normalizeSNI("Worker.Example"): {},
	}
	if !workerSNIInSet("worker.example", workers) {
		t.Fatal("breaker did not match case-varied SNI")
	}
}
