package main

import (
	"context"
	"encoding/json"
	"fmt"

	"net/url"
	"strconv"
	"strings"

	"github.com/grafana/grafana-plugin-sdk-go/backend"
	"github.com/grafana/grafana-plugin-sdk-go/data"
	"github.com/srclosson/object-datasource/pkg/models"
)

// Profile verbs (docs/verbs-layer.md): profileTypes and profile read the
// Grafana Pyroscope datasource. Canonical names in, canonical names out.

// pyroscopeLabels maps canonical keys to Pyroscope labels; other keys can't
// select profiles and are reported back as ignored, never dropped silently.
var pyroscopeLabels = map[string]string{
	"service.name":       "service_name",
	"k8s.namespace.name": "namespace",
	"span.name":          "span_name",
}

// profileSelector compiles canonical filters into a Pyroscope label
// selector, service_name first. It returns the keys it could not compile.
func profileSelector(filters []models.Filter) (string, []string, error) {
	var svc string
	parts := []string{}
	ignored := []string{}
	for _, f := range filters {
		label, ok := pyroscopeLabels[f.Key]
		switch f.Op {
		case "=", "!=", "=~", "!~":
		default:
			ok = false
		}
		if !ok {
			ignored = append(ignored, f.Key)
			continue
		}
		m := label + f.Op + `"` + escapeLiteral(f.Value) + `"`
		if f.Key == "service.name" && f.Op == "=" && svc == "" {
			svc = m
			continue
		}
		parts = append(parts, m)
	}
	if svc == "" {
		return "", nil, fmt.Errorf("profile verbs need a service.name = <service> filter")
	}
	return "{" + strings.Join(append([]string{svc}, parts...), ",") + "}", ignored, nil
}

// profileTypesFrame lists the canonical types behind the available ids,
// in display order, each once.
func profileTypesFrame(available []string) *data.Frame {
	have := map[string]bool{}
	for _, id := range available {
		if c, ok := canonicalProfileType(id); ok {
			have[c] = true
		}
	}
	types, labels := []string{}, []string{}
	for _, c := range profileTypeOrder {
		if have[c] {
			types = append(types, c)
			labels = append(labels, profileTypeLabel(c))
		}
	}
	return data.NewFrame("profileTypes", data.NewField("type", nil, types), data.NewField("label", nil, labels))
}

// profileTypeIDs asks the Pyroscope datasource which profile type ids the
// selector has data for in the range.
func (d *Datasource) profileTypeIDs(ctx context.Context, orgID int64, target models.DataSourceRef, selector string, tr backend.TimeRange) ([]string, error) {
	q := url.Values{}
	q.Set("label", "__profile_type__")
	q.Set("query", selector)
	q.Set("start", strconv.FormatInt(tr.From.UnixMilli(), 10))
	q.Set("end", strconv.FormatInt(tr.To.UnixMilli(), 10))
	raw, err := d.grafana.resource(ctx, orgID, target.UID, "labelValues", q)
	if err != nil {
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		var wrapped struct {
			Names []string `json:"names"`
		}
		if err2 := json.Unmarshal(raw, &wrapped); err2 != nil {
			return nil, fmt.Errorf("can't read the profile types Pyroscope returned: %w", err)
		}
		ids = wrapped.Names
	}
	return ids, nil
}

// profileQuery answers the profile verbs.
func (d *Datasource) profileQuery(ctx context.Context, orgID int64, oq models.ObjectQuery, q backend.DataQuery) backend.DataResponse {
	if !pyroscopeDialects[oq.Target.Type] {
		return backend.ErrDataResponse(backend.StatusBadRequest,
			fmt.Sprintf("%s reads Pyroscope; datasource type %q has no profile recipe", oq.Verb, oq.Target.Type))
	}
	selector, ignored, err := profileSelector(oq.Filters)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadRequest, err.Error())
	}
	ids, err := d.profileTypeIDs(ctx, orgID, oq.Target, selector, q.TimeRange)
	if err != nil {
		return backend.ErrDataResponse(backend.StatusBadGateway, err.Error())
	}
	var frames data.Frames
	switch oq.Verb {
	case "profileTypes":
		frames = data.Frames{profileTypesFrame(ids)}
	default:
		return backend.ErrDataResponse(backend.StatusBadRequest, fmt.Sprintf("unknown profile verb %q", oq.Verb))
	}
	return backend.DataResponse{Frames: stampProfileFrames(frames, oq, q.RefID, ignored)}
}

// stampProfileFrames gives profile frames the verb metadata other verbs
// carry, plus the filter keys the selector could not honour.
func stampProfileFrames(frames data.Frames, oq models.ObjectQuery, refID string, ignored []string) data.Frames {
	for _, f := range frames {
		f.RefID = refID
		if f.Meta == nil {
			f.Meta = &data.FrameMeta{}
		}
		custom, _ := f.Meta.Custom.(map[string]any)
		if custom == nil {
			custom = map[string]any{}
		}
		custom["otel_signal"] = "profiles"
		custom["verb"] = oq.Verb
		custom["ignoredFilters"] = ignored
		f.Meta.Custom = custom
	}
	return frames
}
