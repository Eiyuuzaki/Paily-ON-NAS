package distribution

import "testing"

func TestEgressSNIIdentityTrimsAndNormalizes(t *testing.T) {
	if got, want := egressSNIIdentity(" Worker.Example. ", "HK"), egressSNIIdentity("worker.example", "HK"); got != want {
		t.Fatalf("egressSNIIdentity() = %q, want %q", got, want)
	}
}

func TestWorkerSNIInSetNormalizesInput(t *testing.T) {
	if !workerSNIInSet("worker.example.", map[string]struct{}{normalizeSNI("Worker.Example"): {}}) {
		t.Fatal("workerSNIInSet() = false, want true")
	}
}

func TestCSVSetLowerNormalizesEntries(t *testing.T) {
	got := csvSetLower(" Worker.Example. , other.example")
	if !got["worker.example"] {
		t.Fatal(`csvSetLower() missing "worker.example"`)
	}
	if !got["other.example"] {
		t.Fatal(`csvSetLower() missing "other.example"`)
	}
}
