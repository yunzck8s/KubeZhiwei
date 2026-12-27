---
name: doc-coauthoring
description: Use this skill when the user wants to collaboratively draft, review, or polish structured technical documents, incident postmortems (复盘报告), RFCs, architecture decision records, change runbooks, or operational SOPs through staged context gathering, outlining, and section-by-section drafting.
---

# Structured Technical Document Co-Authoring

Use this lightweight 3-stage workflow when helping KubeZhiwei users produce high-stakes engineering documents (postmortems, SOPs, RFCs, cluster migration plans) rather than one-off quick answers.

## Stage 1: Gather Context & Ground in Evidence

1. Clarify audience, purpose, and target deliverable format (Markdown `.md`, Word `.docx`, or PDF `.pdf` — load `docx` or `pdf` skill when producing binary files).
2. Ground technical claims directly in real platform evidence first using KubeZhiwei MCP tools (`get_events`, `query_logs`, `get_slo_status`, `get_sla_error_details`, `get_k8s_resource`, `get_pod_logs_k8s`, `list_oom_dumps`, `list_hosts`, `get_node_metrics`) before writing prose. Never invent timelines, error counts, or pod names.
3. In interactive chat sessions, use `AskUserQuestion` in one compact round if business impact, blast radius, owners, or target deadlines are missing. When authoring an incident postmortem from an existing AI alert triage report, reconcile the five-whys root cause chain, SLA error budget impact, and chronological timeline before drafting.

## Stage 2: Align on Outline Before Heavy Drafting

Propose a tight section outline tailored to the document type:
- **Incident Postmortem (故障复盘)**: 影响范围与 SLA 损失 -> 精确时间线 -> 直接根因与深层诱因 -> 检测/响应过程复盘 -> 分级改进 Action Items（责任人/截止期/验证标准）。
- **Architecture / Migration Spec (变更方案)**: 背景与目标 -> 现状边界与风险 -> 目标架构与核心流程 -> 灰度/回滚方案 -> 观测与验收标准。

## Stage 3: Section-by-Section Drafting & Self-Review

1. Draft cleanly using factual, direct engineering language; separate **已确认事实** from **推断**.
2. Save workspace-relative deliverables (e.g. `./postmortem-2026-11-27.md`) so they appear in the user's right-side Artifact panel.
3. Run a brief final audit against completeness, internal metric consistency, and actionable next steps before presenting.
