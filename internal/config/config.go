package config

import (
	"os"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Agents []AgentRef `yaml:"agents"`
	Tools  []ToolRef  `yaml:"tools"`
}

type AgentRef struct {
	Name string `yaml:"name"`
	File string `yaml:"file"`
}

type ToolRef struct {
	Name string `yaml:"name"`
	File string `yaml:"file"`
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}
