// Package filter provides the expr-lang expression evaluation engine used by
// the filtering and naming subsystems.
package filter

import (
	"fmt"
	"reflect"
	"sync"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
)

const (
	maxProgramCacheEntries = 1024
	maxExpressionBytes     = 64 << 10
)

// programCache is a fixed-capacity FIFO ring guarded by a mutex. Compiled
// programs are immutable, and neither reads nor writes evict in-use pointers.
type programCache struct {
	mu    sync.Mutex
	byKey map[string]*vm.Program
	ring  []string
	next  int
}

func newProgramCache(capacity int) *programCache {
	return &programCache{
		byKey: make(map[string]*vm.Program, capacity),
		ring:  make([]string, capacity),
	}
}

func (c *programCache) load(key string) (*vm.Program, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prog, ok := c.byKey[key]
	return prog, ok
}

func (c *programCache) store(key string, prog *vm.Program) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.byKey[key]; exists {
		c.byKey[key] = prog
		return
	}
	if len(c.ring) == 0 {
		return
	}
	if old := c.ring[c.next]; old != "" {
		delete(c.byKey, old)
	}
	c.ring[c.next] = key
	c.next = (c.next + 1) % len(c.ring)
	c.byKey[key] = prog
}

func (c *programCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.byKey)
}

// caches holds compiled expr programs keyed by
// "<expr>\x00<envType>\x00<resultKind>".
var caches = newProgramCache(maxProgramCacheEntries)

// envKey names the environment type a program was compiled against.
//
// The compiled program binds fields by INDEX, not by name: NodeFilterEnv.Server
// is field 0, while SourceFilterEnv field 0 is ID. Reusing a program across
// targets therefore evaluates a correct-looking expression against the wrong
// field and returns a plausible but wrong answer, with no error anywhere.
func envKey(env any) string {
	if env == nil {
		return "nil"
	}
	return reflect.TypeOf(env).String()
}

// compiled returns a cached *vm.Program for the given key, compiling it on first
// access.
func compiled(expression string, cacheKey string, opts ...expr.Option) (*vm.Program, error) {
	if len(expression) > maxExpressionBytes {
		return nil, fmt.Errorf("filter: expression length %d exceeds %d bytes", len(expression), maxExpressionBytes)
	}
	if prog, ok := caches.load(cacheKey); ok {
		return prog, nil
	}
	prog, err := expr.Compile(expression, opts...)
	if err != nil {
		return nil, fmt.Errorf("filter: compile %q: %w", expression, err)
	}
	caches.store(cacheKey, prog)
	return prog, nil
}

// ValidateBool compiles an expression against the env shape without running
// it, so a syntax error is rejected even when the dataset to preview is empty
// (P1-G).
func ValidateBool(expression string, env any) error {
	_, err := compiled(expression, expression+"\x00"+envKey(env)+"\x00bool", expr.Env(env), expr.AsBool())
	return err
}

// EvalBool evaluates expression against env, expecting a bool result.
// env must be a struct compatible with the expression.
func EvalBool(expression string, env any) (bool, error) {
	cacheKey := expression + "\x00" + envKey(env) + "\x00bool"
	prog, err := compiled(expression, cacheKey, expr.Env(env), expr.AsBool())
	if err != nil {
		return false, err
	}
	result, err := vm.Run(prog, env)
	if err != nil {
		return false, fmt.Errorf("filter: eval %q: %w", expression, err)
	}
	b, ok := result.(bool)
	if !ok {
		return false, fmt.Errorf("filter: expression %q returned %T, expected bool", expression, result)
	}
	return b, nil
}

// EvalString evaluates expression against env, expecting a string result.
func EvalString(expression string, env any) (string, error) {
	result, err := evalString(expression, env)
	if err != nil {
		return "", err
	}
	if s, ok := result.(string); ok {
		return s, nil
	}
	return fmt.Sprintf("%v", result), nil
}

// EvalStringStrict rejects non-string results instead of formatting them, so
// config validation cannot mistake a score or bool for a usable name.
func EvalStringStrict(expression string, env any) (string, error) {
	result, err := evalString(expression, env)
	if err != nil {
		return "", err
	}
	s, ok := result.(string)
	if !ok {
		return "", fmt.Errorf("filter: expression %q returned %T, expected string", expression, result)
	}
	return s, nil
}

// evalString shares compilation with the runtime path so validation checks the
// same expression, including results whose type requires the AsAny fallback.
func evalString(expression string, env any) (any, error) {
	// Try compiling with AsKind(reflect.String) first; fall back to AsAny for
	// complex expressions (e.g. ternary chains) the type-checker can't infer.
	cacheKey := expression + "\x00" + envKey(env) + "\x00string"
	prog, err := compiled(expression, cacheKey, expr.Env(env), expr.AsKind(reflect.String))
	if err != nil {
		cacheKey2 := expression + "\x00" + envKey(env) + "\x00any"
		prog2, err2 := compiled(expression, cacheKey2, expr.Env(env), expr.AsAny())
		if err2 != nil {
			return nil, fmt.Errorf("filter: compile %q: %w", expression, err)
		}
		result, err2 := vm.Run(prog2, env)
		if err2 != nil {
			return nil, fmt.Errorf("filter: eval %q: %w", expression, err2)
		}
		return result, nil
	}
	result, err := vm.Run(prog, env)
	if err != nil {
		return nil, fmt.Errorf("filter: eval %q: %w", expression, err)
	}
	return result, nil
}
