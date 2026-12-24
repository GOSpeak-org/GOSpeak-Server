package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

type PluginMetadata struct {
	PluginID    string
	Name        string
	Version     string
	Runtime     string
	Command     []string
	NPMRegistry string
	NPMArgs     []string
}

type metadataFile struct {
	PluginID    string   `yaml:"plugin_id"`
	Name        string   `yaml:"name"`
	Version     string   `yaml:"version"`
	Runtime     string   `yaml:"runtime"`
	Command     []string `yaml:"command"`
	NPMRegistry string   `yaml:"npm_registry"`
	NPMArgs     []string `yaml:"npm_args"`
}

func parseMetadata(raw []byte) (PluginMetadata, error) {
	var file metadataFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		return PluginMetadata{}, fmt.Errorf("parse metadata: %w", err)
	}
	md := PluginMetadata{
		PluginID:    strings.TrimSpace(file.PluginID),
		Name:        strings.TrimSpace(file.Name),
		Version:     strings.TrimSpace(file.Version),
		Runtime:     strings.TrimSpace(file.Runtime),
		Command:     file.Command,
		NPMRegistry: strings.TrimSpace(file.NPMRegistry),
		NPMArgs:     file.NPMArgs,
	}
	if err := validatePluginID(md.PluginID); err != nil {
		return PluginMetadata{}, fmt.Errorf("metadata: %w", err)
	}
	if len(md.Command) == 0 {
		return PluginMetadata{}, errors.New("metadata: command is required")
	}
	if md.Runtime == "" {
		return PluginMetadata{}, errors.New("metadata: runtime is required")
	}
	for _, arg := range md.Command {
		if strings.TrimSpace(arg) == "" {
			return PluginMetadata{}, errors.New("metadata: command must not contain empty arguments")
		}
	}
	if md.Command[0] != md.Runtime {
		return PluginMetadata{}, fmt.Errorf("metadata: command must start with declared runtime %q", md.Runtime)
	}
	return md, nil
}

func validatePluginID(id string) error {
	if id == "" || strings.ContainsAny(id, "/\\:") || id == "." || id == ".." {
		return fmt.Errorf("invalid plugin id: %q", id)
	}
	return nil
}
