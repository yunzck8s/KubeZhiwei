#!/usr/bin/env pwsh
param(
  [ValidateSet("all", "auto")]
  [string]$Scope = "all",
  [string]$Base = ""
)

$ErrorActionPreference = "Stop"

function Invoke-Step {
  param(
    [string]$Label,
    [scriptblock]$Action
  )
  Write-Host "==> $Label" -ForegroundColor Cyan
  & $Action
  if ($LASTEXITCODE -ne 0) {
    throw "Check failed at step [$Label] with exit code $LASTEXITCODE"
  }
}

Push-Location (Split-Path -Parent $PSScriptRoot)
try {
  if ($Scope -eq "all") {
    $gates = @("go", "web", "sidecar", "lines", "context-todo", "notes", "skills", "doc-links", "harness-tests", "helm")
  } else {
    $scopeArgs = @("scripts/change-scope.mjs")
    if (-not [string]::IsNullOrWhiteSpace($Base)) {
      $scopeArgs += @("--base", $Base)
    }
    $scopeJson = & node @scopeArgs
    if ($LASTEXITCODE -ne 0) {
      throw "change-scope.mjs failed with exit code $LASTEXITCODE"
    }
    $scopeObj = $scopeJson | ConvertFrom-Json
    if ($null -eq $scopeObj.gates) {
      throw "change-scope.mjs did not return a gate list"
    }
    $gates = @($scopeObj.gates)
    $pathCount = @($scopeObj.paths).Count
    if ($pathCount -eq 0) {
      Write-Host "==> [SKIP] Scope=auto: no changed paths detected." -ForegroundColor Yellow
      exit 0
    }
    Write-Host "==> Scope=auto surfaces: $($scopeObj.surfaces -join ', ') ($pathCount changed path(s))" -ForegroundColor Cyan
    Write-Host "==> Gates: $($gates -join ', ')" -ForegroundColor Cyan
  }

  switch ($gates) {
    "go" {
      Invoke-Step "Go static analysis (go vet)" { go vet ./config/... ./controller/... ./middle/... ./model/... ./service/... ./store/... ./third/... ./utils/... ./internal/... ./cmd/... ./web/... ./scripts/helmschema/... . }
      Invoke-Step "Go compile check (go build)" { go build ./... }
      Invoke-Step "Go unit & contract tests (go test)" { go test ./config/... ./controller/... ./middle/... ./model/... ./service/... ./store/... ./third/... ./utils/... ./internal/... ./cmd/... ./scripts/helmschema/... . }
    }
    "helm-schema" {
      Invoke-Step "Go Helm schema validator tests" { go test ./scripts/helmschema/... }
    }

    "web" {
      Invoke-Step "Frontend ESLint + CDS 4.0 AST gates" { npm --prefix web run lint }
      Invoke-Step "Frontend TypeScript project-references check (tsc -b)" { npm --prefix web run typecheck }
      Invoke-Step "Frontend unit tests (node --test)" { npm --prefix web test }
    }
    "web-contracts" {
      Invoke-Step "Cross-stack AI Web contract tests" {
        Push-Location web
        try {
          node --test tests/remediationModel.test.ts tests/interactiveToolsContract.test.ts tests/toolDecisionPolicy.test.ts tests/openapiWireContract.test.ts
        } finally {
          Pop-Location
        }
      }
    }

    { $_ -in @("sidecar", "sidecar-contracts") } {
      Invoke-Step "Agent sidecar unit tests (node --test)" { npm --prefix agent-sidecar test }
      if ($_ -eq "sidecar-contracts") { continue }
      if (Test-Path "agent-sidecar/node_modules/typescript/bin/tsc") {
        Invoke-Step "Agent sidecar TypeScript check" { npm --prefix agent-sidecar run typecheck }
      } else {
        $sidecarDirty = git status --porcelain -- agent-sidecar 2>$null
        if ($sidecarDirty -or $Scope -eq "auto") {
          throw "agent-sidecar/ changed, but agent-sidecar/node_modules is missing. Run 'npm --prefix agent-sidecar ci' first."
        }
        Write-Host "==> [SKIP] Agent sidecar TypeScript check (agent-sidecar unchanged & node_modules not installed)" -ForegroundColor Yellow
      }
    }

    "lines" {
      Invoke-Step "Source file line-limit ratchet (<=1000 or baseline)" { node scripts/check-file-lines.mjs }
    }
    "context-todo" {
      Invoke-Step "Go context.TODO() ratchet" { node scripts/check-context-todo.mjs }
    }
    "notes" {
      Invoke-Step "Agent notes format & seal verification" { node scripts/verify-agent-notes.mjs }
    }
    "skills" {
      Invoke-Step "Agent skills & .claude/skills stub sync" { node scripts/verify-agent-skills.mjs }
    }
    "doc-links" {
      Invoke-Step "Agent docs relative links & line/char budgets" { node scripts/verify-doc-links.mjs }
    }
    "harness-tests" {
      Invoke-Step "Harness scripts unit tests (node --test)" { node --test "scripts/tests/*.test.mjs" }
    }

    "helm" {
      if (Get-Command helm -ErrorAction SilentlyContinue) {
        Invoke-Step "Helm Chart lint (default & examples + subcharts)" {
          helm lint deploy/helm/kubea --with-subcharts
          if ($LASTEXITCODE -ne 0) { return }
          helm lint deploy/helm/kubea --with-subcharts --set valkey.mode=sentinel
          if ($LASTEXITCODE -ne 0) { return }
          helm lint deploy/helm/kubea --with-subcharts -f deploy/helm/kubea/examples/values-standalone.yaml
          if ($LASTEXITCODE -ne 0) { return }
          helm lint deploy/helm/kubea --with-subcharts -f deploy/helm/kubea/examples/values-prod.yaml
          if ($LASTEXITCODE -ne 0) { return }
          helm lint deploy/helm/kubea --with-subcharts -f deploy/helm/kubea/examples/values-offline.yaml
        }
        Invoke-Step "Helm Chart template & strict K8s schema contract tests" { node scripts/check-helm.mjs }
        if (Get-Command kubeconform -ErrorAction SilentlyContinue) {
          Invoke-Step "kubeconform strict Kubernetes schema check" {
            $renderProfiles = @(
              @(),
              @("--set", "valkey.mode=sentinel"),
              @("-f", "deploy/helm/kubea/examples/values-prod.yaml"),
              @("-f", "deploy/helm/kubea/examples/values-standalone.yaml"),
              @("-f", "deploy/helm/kubea/examples/values-offline.yaml")
            )
            foreach ($extra in $renderProfiles) {
              $rendered = helm template kubea deploy/helm/kubea -n default @extra
              if ($LASTEXITCODE -ne 0) { return }
              $rendered | kubeconform -strict -ignore-missing-schemas -summary
              if ($LASTEXITCODE -ne 0) { return }
            }
          }
        } else {
          Write-Host "==> [INFO] kubeconform not installed; offline strict K8s schema validation ran via scripts/helmschema." -ForegroundColor Yellow
        }
      } else {
        Write-Host "==> [SKIP] Helm Chart checks (helm CLI not installed)" -ForegroundColor Yellow
      }
    }
    default { throw "Unknown gate: $_" }
  }
  Write-Host "`nAll checks passed (Scope=$Scope)." -ForegroundColor Green
} finally {
  Pop-Location
}
