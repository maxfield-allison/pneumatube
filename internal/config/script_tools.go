package config

import (
	"errors"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/scriptlibrary"
)

type scriptToolSelection struct {
	all   bool
	names []string
}

func (s *scriptToolSelection) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" && node.Value == "all" {
		s.all = true
		return nil
	}
	if node.Kind != yaml.SequenceNode {
		return errors.New(`script_tools must be a list of saved script names or "all"`)
	}
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
			return errors.New("script_tools list entries must be script names")
		}
		s.names = append(s.names, item.Value)
	}
	return nil
}

func (s scriptToolSelection) resolve(entries []scriptlibrary.Entry, direct []string) ([]string, error) {
	names := s.names
	if s.all {
		if len(entries) == 0 {
			return nil, errors.New(`script_tools: "all" requires a script_library_file`)
		}
		names = make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name)
		}
	}
	if err := scriptlibrary.ValidateToolNames(names, entries, direct); err != nil {
		return nil, err
	}
	return names, nil
}
