package workerhealth

import "testing"

func TestNextUnknownStateNormalizesToHealthy(t *testing.T) {
	st, bad, good, incon := Next(State("corrupt"), RoundInconclusive, 3, 4, 5, false)
	if st != Healthy || bad != 0 || good != 0 || incon != 0 {
		t.Fatalf("Next unknown state = (%v,%d,%d,%d), want (%v,0,0,0)", st, bad, good, incon, Healthy)
	}
}
