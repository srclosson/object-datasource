package models

import (
	"encoding/json"
	"fmt"
)

// ObjectQuery is a panel's or alert rule's query: a reference to a query link, which is
// resolved from the datasource settings each time it runs
type ObjectQuery struct {
	LinkID string `json:"linkId,omitempty"`
	// Name is the link's path in the tree, kept for display and as a fallback for links
	// saved before they had ids
	Name string `json:"name,omitempty"`
	// Variables are the values of the dashboard variables the link's query uses
	Variables map[string]VarValue `json:"variables,omitempty"`
	// Filters are canonical (semantic-convention) filters the caller applies to the
	// link's operation — e.g. {key: "status.code", op: "=", value: "error"}. They are
	// compiled per target datasource dialect (see package filters in the datasource
	// package) and injected where the link's query carries a ${__filters:raw} marker.
	// Keys are semantic-convention names only; dialect labels never cross this boundary.
	Filters []Filter `json:"filters,omitempty"`
	// Verb selects a canonical question (verb layer, docs/verbs-layer.md) instead of a
	// link: the backend synthesizes the target dialect's entire query. LinkID/Name are
	// ignored when Verb is set.
	Verb string `json:"verb,omitempty"`
	// Target is the datasource the verb runs against
	Target DataSourceRef `json:"target,omitempty"`
	// Params are the verb's canonical parameters (e.g. metric: "service.call.rate" for
	// aggregate). Values are canonical only; dialect terms never cross this boundary.
	Params map[string]VarValue `json:"params,omitempty"`
}

// Filter is one canonical filter: a semantic-convention key, a comparison
// operator and a value. The value is literal for '=' and '!=' and a regex for
// '=~' and '!~'.
type Filter struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// VarValue is a template variable's value: one value, or several for a multi-value variable
type VarValue []string

// UnmarshalJSON accepts a string or an array of strings
func (v *VarValue) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*v = VarValue{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("a variable's value must be a string or an array of strings")
	}
	*v = many
	return nil
}
