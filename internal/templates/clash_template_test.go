package templates

import (
	"encoding/json"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDefaultClashTemplateDoesNotOpenLAN(t *testing.T) {
	var cfg struct {
		AllowLAN    bool   `yaml:"allow-lan"`
		BindAddress string `yaml:"bind-address"`
	}
	if err := yaml.Unmarshal(clashTemplate, &cfg); err != nil {
		t.Fatalf("parse clash.yaml: %v", err)
	}
	if cfg.AllowLAN {
		t.Fatal("default clash template must not allow LAN connections")
	}
	if cfg.BindAddress != "127.0.0.1" {
		t.Fatalf("bind-address = %q, want 127.0.0.1", cfg.BindAddress)
	}

	wrapped, ok := Default("clash")
	if !ok {
		t.Fatal("Default(clash) missing")
	}
	var envelope struct {
		Template string `json:"template"`
	}
	if err := json.Unmarshal(wrapped, &envelope); err != nil || envelope.Template == "" {
		t.Fatalf("Default(clash) wrapper invalid: %v", err)
	}
}
