package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/srclosson/object-datasource/semantic"
	"go.yaml.in/yaml/v3"
)

// The parts of the semantic-conventions model YAML the vocabulary reads.
// Everything else in a group (notes, examples, requirement levels, entity
// associations, annotations) stays out of the vocabulary.
type modelFile struct {
	Groups []group `yaml:"groups"`
}

type group struct {
	ID         string      `yaml:"id"`
	Type       string      `yaml:"type"`
	MetricName string      `yaml:"metric_name"`
	Brief      string      `yaml:"brief"`
	Stability  string      `yaml:"stability"`
	Instrument string      `yaml:"instrument"`
	Unit       string      `yaml:"unit"`
	Attributes []attribute `yaml:"attributes"`
	Deprecated yaml.Node   `yaml:"deprecated"`
}

type attribute struct {
	ID         string    `yaml:"id"`
	Ref        string    `yaml:"ref"`
	Type       yaml.Node `yaml:"type"`
	Brief      string    `yaml:"brief"`
	Stability  string    `yaml:"stability"`
	Deprecated yaml.Node `yaml:"deprecated"`
}

// parseModel builds the vocabulary from the model's YAML files, keyed by path.
// Attributes come from the registry groups (registry.*), where each is defined
// once; metrics from the metric groups. A key defined twice is an error rather
// than a silent last-one-wins.
func parseModel(files map[string][]byte) (attrs map[string]semantic.Attribute, metrics map[string]semantic.Metric, err error) {
	attrs = map[string]semantic.Attribute{}
	metrics = map[string]semantic.Metric{}
	attrFrom := map[string]string{}
	metricFrom := map[string]string{}

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, path := range paths {
		var mf modelFile
		if err := yaml.Unmarshal(files[path], &mf); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, g := range mf.Groups {
			switch {
			case g.Type == "attribute_group" && strings.HasPrefix(g.ID, "registry."):
				for _, a := range g.Attributes {
					if a.ID == "" {
						continue // a ref into another group, not a definition
					}
					if prev, dup := attrFrom[a.ID]; dup {
						return nil, nil, fmt.Errorf("%s: attribute %s is already defined in %s", path, a.ID, prev)
					}
					typ, members, err := attributeType(a.Type)
					if err != nil {
						return nil, nil, fmt.Errorf("%s: attribute %s: %w", path, a.ID, err)
					}
					dep, err := deprecation(a.Deprecated)
					if err != nil {
						return nil, nil, fmt.Errorf("%s: attribute %s: %w", path, a.ID, err)
					}
					attrs[a.ID] = semantic.Attribute{
						Type:       typ,
						Brief:      oneLine(a.Brief),
						Stability:  a.Stability,
						Members:    members,
						Deprecated: dep,
					}
					attrFrom[a.ID] = path
				}
			case g.Type == "metric" && g.MetricName != "":
				if prev, dup := metricFrom[g.MetricName]; dup {
					return nil, nil, fmt.Errorf("%s: metric %s is already defined in %s", path, g.MetricName, prev)
				}
				dep, err := deprecation(g.Deprecated)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: metric %s: %w", path, g.MetricName, err)
				}
				metrics[g.MetricName] = semantic.Metric{
					Instrument: g.Instrument,
					Unit:       g.Unit,
					Brief:      oneLine(g.Brief),
					Stability:  g.Stability,
					Attributes: metricAttributes(g.Attributes),
					Deprecated: dep,
				}
				metricFrom[g.MetricName] = path
			}
		}
	}
	if len(attrs) == 0 {
		return nil, nil, fmt.Errorf("no registry attributes found: is this the model directory?")
	}
	return attrs, metrics, nil
}

// attributeType reads an attribute's type: a scalar (string, int[],
// template[string]…) or an enum, whose members' values are kept.
func attributeType(n yaml.Node) (string, []string, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value, nil, nil
	case yaml.MappingNode:
		var enum struct {
			Members []struct {
				Value yaml.Node `yaml:"value"`
			} `yaml:"members"`
		}
		if err := n.Decode(&enum); err != nil {
			return "", nil, err
		}
		members := make([]string, 0, len(enum.Members))
		for _, m := range enum.Members {
			members = append(members, m.Value.Value)
		}
		return "enum", members, nil
	case 0:
		return "", nil, fmt.Errorf("no type")
	}
	return "", nil, fmt.Errorf("unexpected type node (kind %d)", n.Kind)
}

// deprecation reads a deprecated block: the structured form (reason,
// renamed_to, note), or an older free-text string.
func deprecation(n yaml.Node) (*semantic.Deprecation, error) {
	switch n.Kind {
	case 0:
		return nil, nil
	case yaml.ScalarNode:
		return &semantic.Deprecation{Reason: "uncategorized", Note: oneLine(n.Value)}, nil
	}
	var d struct {
		Reason    string `yaml:"reason"`
		RenamedTo string `yaml:"renamed_to"`
		Note      string `yaml:"note"`
	}
	if err := n.Decode(&d); err != nil {
		return nil, err
	}
	return &semantic.Deprecation{Reason: d.Reason, RenamedTo: d.RenamedTo, Note: oneLine(d.Note)}, nil
}

// metricAttributes are the keys a metric references or defines, sorted and
// unique. Attributes pulled in through ref_group or extends are not followed.
func metricAttributes(list []attribute) []string {
	seen := map[string]bool{}
	var keys []string
	for _, a := range list {
		k := a.Ref
		if k == "" {
			k = a.ID
		}
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// oneLine folds YAML's multi-line text into one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
