package base64fmt

import (
	"errors"
	"testing"

	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/format/links"
	"github.com/Eiyuuzaki/paily-on-nas/third_party/paily-fetch/node"
)

func TestGeneratorNoLinksEmitted(t *testing.T) {
	n, err := node.New(map[string]any{
		"name":   "test",
		"type":   "ss",
		"server": "example.com",
		"port":   443,
		"cipher": "aes-128-gcm",
	})
	if err != nil {
		t.Fatal(err)
	}
	g := (&factory{}).NewGenerator()
	g.Push(n, "")
	_, err = g.Generate(nil)
	if !errors.Is(err, links.ErrNoLinksEmitted) {
		t.Fatalf("Generate() error = %v, want links.ErrNoLinksEmitted", err)
	}
}
