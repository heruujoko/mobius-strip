# Outer Loop Signal Triage & Human Permission Gate Design

**Date:** 2026-12-27
**Status:** Active (v1.1 / PR #2)
**Branch:** `feat/outer-triage-permission-gate`

---

## 1. Problem & Goal

In `mobius-strip` v1, incoming signals go straight from `IngestSignal` into `ingested` (waking the Outer Manager LLM on every burst), and Candidates needing human approval sit passively in SQLite as `awaiting_gate` with no structured permission prompt, no untrusted-source guardrails, no incremental evidence attachment, no clarification loop, and no SLA reminders or fail-closed expiry.

This design turns the Outer Loop into two crisp, composable subsystems:
1. **Deterministic Pre-Triage Pipeline (`internal/triage`)** — runs synchronously at 0 token cost before waking the Outer Manager LLM (source trust classification, noise suppression, prompt-injection risk flagging, and open-candidate affinity matching).
2. **Active Human Permission Gate (`ApprovalRequest` + `GatePromptOut` + `ApprovalWatchdog`)** — fail-closed trust enforcement at the Möbius seam, emitting structured permission requests on `bus.gate` that any external human-channel adapter (Slack, Discord, desktop, Telegram, mock) or the CLI inbox can render and answer with 4-way decisions (`approve` + constraints, `defer`, `reject`, `request_info`).

---

## 2. Architecture & Data Flow

```text
  External Adapters (Slack / Jira / Social / PagerDuty / Mock)
        │  POST /v1/signals (SignalIn)
        ▼
┌─────────────────────────────────────────────────────────────────────────┐
│ DETERMINISTIC PRE-TRIAGE (internal/triage, 0 LLM tokens)                │
│  1. Source Trust Tier: trusted (pagerduty/monitoring/oncall) vs         │
│     untrusted (slack/social/jira-cross-team/github)                     │
│  2. Noise/Spam Filter: ignore_sources / ignore_authors / min_summary    │
│     ──▶ dismissed (signal.noise_suppressed, no LLM wake)                │
│  3. Prompt-Injection Scanner: flags directive overrides on untrusted    │
│     inputs (suspected_injection=true -> fail-closed human gate)         │
│  4. Open-Candidate Affinity Matcher (exact source_ref or Jaccard >=0.6) │
│     ──▶ auto-attaches to open Candidate + updates ApprovalRequest       │
│         + emits bus.gate/gate.prompt_updated (no LLM wake!)             │
│  5. Novel Signal ──▶ signal.ingested ──▶ debounced Outer Manager LLM    │
└───────────────────────────────────┬─────────────────────────────────────┘
                                    ▼
┌─────────────────────────────────────────────────────────────────────────┐
│ OUTER MANAGER LLM (bounded snapshot with trust & injection tags)        │
│  Intents: propose_candidate | attach_signal_to_candidate |              │
│           dismiss_signal | request_clarification | draft_delivery_notice│
└───────────────────────────────────┬─────────────────────────────────────┘
                                    ▼
┌─────────────────────────────────────────────────────────────────────────┐
│ FAIL-CLOSED TRUST-AWARE POLICY GATE                                     │
│  • Any suspected_injection -> HARD GateAwaitHuman                       │
│  • Any untrusted source (when require_trusted_source=true)              │
│    -> HARD GateAwaitHuman (even if severity_hint == "critical"!)        │
│  • Trusted source matching auto_promote rule -> GateAutoPromote         │
└──────────────┬──────────────────────────────────────────┬───────────────┘
               │ GateAutoPromote                          │ GateAwaitHuman
               ▼                                          ▼
     WorkItem (promoted)                     ApprovalRequest (SQLite)
     -> inner.work_item                      + bus.gate/gate.prompt_requested
                                                          │
                       ┌──────────────────────────────────┤
                       │  Human-Channel Adapters / CLI    │  ApprovalWatchdog
                       │  (WS /v1/stream -> topic=bus.gate│  • Reminder SLA -> gate.reminder
                       │   POST /v1/approvals/{id}/respond│  • Expiry -> expired + defer (fail-closed!)
                       ▼                                  ▼
         4-Way Human Response:
         • approve (+ priority_override, constraints[]) -> WorkItem (with constraints!)
         • request_info (+ question) -> Candidate -> triaging + wakes Outer Manager!
         • defer -> Candidate deferred
         • reject -> Candidate dismissed
```

---

## 3. Domain Contracts

### 3.1 Triage Metadata on `SignalIn`
```go
type SourceTrust string // "trusted" | "untrusted"

type TriageAssessment struct {
    TrustLevel         SourceTrust `json:"trust_level"`
    SuspectedInjection bool        `json:"suspected_injection"`
    Action             string      `json:"action"` // route_to_llm | attached_to_candidate | suppressed_noise
    MatchedCandidateID string      `json:"matched_candidate_id,omitempty"`
    Reasons            []string    `json:"reasons,omitempty"`
}
```
Stored alongside `SignalIn` (`TrustLevel`, `SuspectedInjection`, `Triage`) and surfaced explicitly in `OuterSnapshot.IngestedSignals` so the Outer Manager knows which payloads are untrusted user data.

### 3.2 `ApprovalRequest` & Unified `GatePromptOut`
```go
type ApprovalStatus string // pending | approved | deferred | rejected | info_requested | expired

type ApprovalEvidence struct {
    SignalID           string      `json:"signal_id"`
    Source             string      `json:"source"`
    SourceRef          string      `json:"source_ref"`
    Author             string      `json:"author,omitempty"`
    Summary            string      `json:"summary"`
    TrustLevel         SourceTrust `json:"trust_level"`
    SuspectedInjection bool        `json:"suspected_injection,omitempty"`
}

type GatePromptOut struct {
    ApprovalID        string             `json:"approval_id"`
    CandidateID       string             `json:"candidate_id"`
    Title             string             `json:"title"`
    Summary           string             `json:"summary"`
    WhyHumanNeeded    string             `json:"why_human_needed"`
    RecommendedAction string             `json:"recommended_action"`
    RiskFlags         []string           `json:"risk_flags"`
    Evidence          []ApprovalEvidence `json:"evidence"`
    Options           []string           `json:"options"`
    ReminderCount     int                `json:"reminder_count"`
    ExpiresAt         time.Time          `json:"expires_at"`
    RespondEndpoint   string             `json:"respond_endpoint"`
}
```

### 3.3 `WorkItem` Constraints & `Candidate` Human Feedback
- `WorkItem` gains `Priority int` and `Constraints []string` so human approval constraints flow directly into `InnerSnapshot` and Inner Manager decomposition.
- `Candidate` gains `RecommendedAction string`, `RiskFlags []string`, `HumanQuestion string` (populated on `request_info`), and `EvidenceCount int`.

---

## 4. Configuration (`mobius.toml`)

```toml
[triage]
trusted_sources = ["pagerduty", "monitoring", "oncall"]
ignore_sources = []
ignore_authors = []
min_summary_len = 5
dedupe_similarity_threshold = 0.60

[policy]
require_trusted_source_for_auto_promote = true
auto_promote_kinds = []
auto_promote_severities = ["critical"]
auto_merge_pr = false
approval_ttl_hours = 24
approval_reminder_hours = 4
approval_max_reminders = 3
```

---

## 5. Safety & Fail-Closed Guarantees
1. **No fail-open on timeout:** Expired `ApprovalRequest`s ALWAYS transition to `expired` and defer the `Candidate` — never auto-promote.
2. **No prompt-injection bypass:** Untrusted signals containing instruction-override patterns (`ignore previous instructions`, `bypass policy`, `force auto-promote`, `set severity critical`) set `suspected_injection = true`, forcing `GateAwaitHuman` and flagging `risk_flags: ["suspected_injection"]`.
3. **No untrusted critical spoofing:** External/untrusted adapters cannot self-promote by sending `severity_hint: "critical"`.
4. **Backward compatibility:** Existing `/v1/gates/{candidate_id}/decide` remains supported and synchronizes any pending `ApprovalRequest` for that candidate.
