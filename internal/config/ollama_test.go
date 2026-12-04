package config

import (
	"testing"
	"time"
)

func TestOllamaSettings(t *testing.T) {
	values := map[string]string{}
	env := func(key string) (string, bool) { value, ok := values[key]; return value, ok }
	cfg, err := loadOllama(env)
	if err != nil || cfg.Model != "qwen3:4b" || cfg.Timeout != 2*time.Minute {
		t.Fatalf("Ollama defaults = %+v, %v", cfg, err)
	}
	values["AGENT_OLLAMA_MODEL"], values["AGENT_OLLAMA_TIMEOUT"] = "qwen3:8b", "75s"
	cfg, err = loadOllama(env)
	if err != nil || cfg.Model != "qwen3:8b" || cfg.Timeout != 75*time.Second {
		t.Fatalf("Ollama overrides = %+v, %v", cfg, err)
	}
	values["AGENT_OLLAMA_MODEL"] = "some-model:cloud"
	if _, err := loadOllama(env); err == nil {
		t.Fatal("cloud model accepted")
	}
}
