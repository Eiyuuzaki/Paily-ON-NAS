package filter

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	exprlang "github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
)

func TestCompiledProgramCacheRingEvictsOldest(t *testing.T) {
	pc := newProgramCache(16)
	for i := 0; i < 20; i++ {
		prog, err := exprlang.Compile("true")
		if err != nil {
			t.Fatal(err)
		}
		pc.store(fmt.Sprintf("key-%d", i), prog)
	}
	if got := pc.len(); got != 16 {
		t.Fatalf("cache len = %d, want 16", got)
	}
	for i := 0; i < 4; i++ {
		if _, ok := pc.load(fmt.Sprintf("key-%d", i)); ok {
			t.Fatalf("oldest key-%d was not evicted", i)
		}
	}
	for i := 4; i < 20; i++ {
		if _, ok := pc.load(fmt.Sprintf("key-%d", i)); !ok {
			t.Fatalf("recent key-%d missing", i)
		}
	}
	// Updating an existing key must not consume another ring slot.
	extra, err := exprlang.Compile("true")
	if err != nil {
		t.Fatal(err)
	}
	pc.store("key-19", extra)
	if pc.len() != 16 {
		t.Fatalf("overwrite changed cache size to %d", pc.len())
	}
}

func TestCompiledGlobalCacheBoundedAndLengthLimited(t *testing.T) {
	for i := 0; i < maxProgramCacheEntries+50; i++ {
		expression := fmt.Sprintf("Server != %q", fmt.Sprintf("missing-%d.example.com", i))
		if _, err := EvalBool(expression, NodeFilterEnv{}); err != nil {
			t.Fatalf("EvalBool %d: %v", i, err)
		}
	}
	if got := caches.len(); got > maxProgramCacheEntries {
		t.Fatalf("global cache size %d exceeds limit %d", got, maxProgramCacheEntries)
	}

	before := caches.len()
	overlong := strings.Repeat("true || ", maxExpressionBytes/8+32) + "true"
	if len(overlong) <= maxExpressionBytes {
		t.Fatalf("fixture length %d not over limit", len(overlong))
	}
	cacheKey := "overlong-test-key"
	if _, err := compiled(overlong, cacheKey, exprlang.AsBool()); err == nil {
		t.Fatal("overlong expression compiled without error")
	}
	if _, ok := caches.load(cacheKey); ok {
		t.Fatal("overlong expression was cached")
	}
	if got := caches.len(); got != before {
		t.Fatalf("overlong expression changed cache size: before=%d after=%d", before, got)
	}
}

func TestCompiledCacheHitAndEnvironmentIsolation(t *testing.T) {
	type envA struct{ Value int }
	type envB struct{ Value int }
	expression := "Value > 0"
	if envKey(envA{}) == envKey(envB{}) {
		t.Fatal("distinct named types produced identical envKey")
	}
	p1, err := compiled(expression, expression+"\x00"+envKey(envA{})+"\x00bool", exprlang.Env(envA{}), exprlang.AsBool())
	if err != nil {
		t.Fatal(err)
	}
	p1Again, err := compiled(expression, expression+"\x00"+envKey(envA{})+"\x00bool", exprlang.Env(envA{}), exprlang.AsBool())
	if err != nil || p1Again != p1 {
		t.Fatalf("cache hit did not return cached program: %v", err)
	}
	p2, err := compiled(expression, expression+"\x00"+envKey(envB{})+"\x00bool", exprlang.Env(envB{}), exprlang.AsBool())
	if err != nil {
		t.Fatal(err)
	}
	if p2 == p1 {
		t.Fatal("different environment types shared a compiled program")
	}
	for _, tc := range []struct {
		prog *vm.Program
		env  any
	}{{p1, envA{Value: 1}}, {p2, envB{Value: 2}}} {
		out, err := vm.Run(tc.prog, tc.env)
		if err != nil || out != true {
			t.Fatalf("vm.Run = (%v, %v), want true", out, err)
		}
	}
}

func TestCompiledConcurrentLoadStore(t *testing.T) {
	const workers = 12
	const iterations = 80
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				expression := fmt.Sprintf("Score >= 0 && %d >= 0", (w+i)%40)
				if _, err := EvalBool(expression, NodeFilterEnv{Score: 0.5}); err != nil {
					errs <- err
					return
				}
			}
			errs <- nil
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := caches.len(); got > maxProgramCacheEntries {
		t.Fatalf("cache grew past capacity under concurrency: %d", got)
	}
}
