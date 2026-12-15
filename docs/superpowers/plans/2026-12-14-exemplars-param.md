# Exemplars param on service.p95.latency — bridge Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** When the `aggregate` verb for `service.p95.latency` carries `params.exemplars = ["true"]`, the Prometheus query model asks for exemplars.

**Architecture:** In `pkg/verbs.go`, set `model["exemplar"] = true` on the model that is built for that one metric, and only when the param is present. Everything else is unchanged.

**Tech Stack:** Go, grafana-plugin-sdk-go.

**Spec:** /Users/stephanieclosson/src/app-drilldown-toolbar/docs/superpowers/specs/2026-12-14-annotations-exemplars-design.md

## Global Constraints

- **Only one metric.** Only `service.p95.latency` honours the param. Any other metric ignores it, so the expr and model are unchanged.
- **Accepted values.** Only the exact value `"true"` turns exemplars on; anything else is ignored.
- **The selector is not touched.** The filters contract (a failing filter is an error) is unchanged.

## Review Focus

1. **The default model is byte-identical.** A query without the param produces exactly today's model, so existing callers and the trust checks see no change.
2. **Nothing else is widened.** The param never changes the expr or the selector.

---

### Task 1: exemplar flag

**Files:**
- Modify: `pkg/verbs.go`
- Test: `pkg/verbs_test.go`

- [ ] **Step 1: Failing tests.**
  - `TestAggregateP95ExemplarsParam`: the model has `exemplar == true`.
  - `TestAggregateP95NoExemplarsByDefault`: there is no `exemplar` key.
  - `TestAggregateRateIgnoresExemplars`: `service.call.rate` with the param has no key.
  - `TestAggregateP95ExemplarsOtherValue`: `"yes"` has no key.
- [ ] **Step 2: Run** `go test ./pkg/...`. Expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test ./...`, `go vet ./...` and `npm run build`. Expect PASS.
- [ ] **Step 5: Commit** `feat(verbs): service.p95.latency can ask for exemplars`.
