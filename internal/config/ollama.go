package config

import (
	"errors"
	"strings"
	"time"
)

type Ollama struct {
	Model   string
	Timeout time.Duration
}

func loadOllama(lookup func(string) (string, bool)) (Ollama, error) {
	cfg := Ollama{Model: "qwen3:4b", Timeout: 2 * time.Minute}
	if model, ok := lookup("AGENT_OLLAMA_MODEL"); ok {
		cfg.Model = strings.TrimSpace(model)
		if cfg.Model == "" || strings.HasSuffix(strings.ToLower(cfg.Model), "cloud") {
			return Ollama{}, errors.New("AGENT_OLLAMA_MODEL must be a local model name")
		}
	}
	if timeout, ok := lookup("AGENT_OLLAMA_TIMEOUT"); ok {
		value, err := positiveDuration("AGENT_OLLAMA_TIMEOUT", timeout)
		if err != nil {
			return Ollama{}, err
		}
		cfg.Timeout = value
	}
	return cfg, nil
}
