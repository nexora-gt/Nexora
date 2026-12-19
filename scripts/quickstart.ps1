# Build and run Nexora natively (without Docker).
#
# Requirements:
#   - Go 1.27+, Node.js 24+/npm, Git, and a reachable PostgreSQL database.
#   - Existing PostgreSQL role/database (defaults: nexora/nexora @ localhost:5432/nexora_dev).
#     Create them with:
#       psql -U postgres -c "CREATE USER nexora WITH PASSWORD 'nexora' CREATEDB;"
#       psql -U postgres -c "CREATE DATABASE nexora_dev OWNER nexora;"
#
# Environment overrides:
#   NEXORA_DATABASE_URL  postgres://nexora:nexora@127.0.0.1:5432/nexora_dev?sslmode=disable
#   NEXORA_EXTERNAL_URL  http://localhost:8080
#   NEXORA_LISTEN_ADDR   127.0.0.1:8080
#   NEXORA_DATA_DIR      .\data
#   NEXORA_CONFIG        path to a JSON config (defaults to configs\nexora.local.json if present)
#
# Usage:
#   .\scripts\quickstart.ps1                 # build and start
#   .\scripts\quickstart.ps1 -BuildOnly      # build UI + binary only

param(
  [switch]$BuildOnly
)

$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")

foreach ($cmd in @("go", "node", "npm", "git")) {
  if (-not (Get-Command $cmd -ErrorAction SilentlyContinue)) {
    throw "Missing required command: $cmd"
  }
}

if (-not (Test-Path "web/node_modules")) {
  Write-Host "==> Installing frontend dependencies (npm ci)"
  Push-Location web
  try {
    npm ci --no-audit --no-fund
    if ($LASTEXITCODE -ne 0) { throw "npm ci failed" }
  } finally {
    Pop-Location
  }
}

Write-Host "==> Building frontend"
Push-Location web
try {
  npm run build
  if ($LASTEXITCODE -ne 0) { throw "frontend build failed" }
} finally {
  Pop-Location
}

New-Item -ItemType Directory -Force "bin" | Out-Null
$isWindowsHost = ([System.IO.Path]::DirectorySeparatorChar -eq '\') -or ($env:OS -eq "Windows_NT")
$bin = if ($isWindowsHost) { "bin/nexora.exe" } else { "bin/nexora" }

Write-Host "==> Building Nexora binary ($bin)"
go build -trimpath -o $bin ./cmd/nexora
if ($LASTEXITCODE -ne 0) { throw "go build failed" }

if ($BuildOnly) {
  Write-Host "Built $bin"
  exit 0
}

if (-not $env:NEXORA_EXTERNAL_URL) { $env:NEXORA_EXTERNAL_URL = "http://localhost:8080" }
if (-not $env:NEXORA_LISTEN_ADDR) { $env:NEXORA_LISTEN_ADDR = "127.0.0.1:8080" }
if (-not $env:NEXORA_DATA_DIR) { $env:NEXORA_DATA_DIR = Join-Path (Get-Location) "data" }
if (-not $env:NEXORA_DATABASE_URL) {
  $env:NEXORA_DATABASE_URL = "postgres://nexora:nexora@127.0.0.1:5432/nexora_dev?sslmode=disable"
}
New-Item -ItemType Directory -Force $env:NEXORA_DATA_DIR | Out-Null

$config = if ($env:NEXORA_CONFIG) { $env:NEXORA_CONFIG } else { "configs/nexora.local.json" }
$startArgs = @()
if (Test-Path $config) {
  Write-Host "==> Using config: $config (environment variables override file values)"
  $startArgs = @("--config", $config)
} else {
  Write-Host "==> No config file at $config; using environment variables and defaults"
}

$dbDisplay = ($env:NEXORA_DATABASE_URL -split '\?')[0]
Write-Host "==> Starting Nexora"
Write-Host "    URL:      $($env:NEXORA_EXTERNAL_URL)"
Write-Host "    Listen:   $($env:NEXORA_LISTEN_ADDR)"
Write-Host "    Data dir: $($env:NEXORA_DATA_DIR)"
Write-Host "    Database: $dbDisplay"

$binPath = Join-Path (Get-Location) $bin
& $binPath @startArgs
$code = $LASTEXITCODE
if ($code -ne 0) {
  Write-Host ""
  Write-Host "Nexora exited with an error." -ForegroundColor Yellow
  Write-Host "Checklist:"
  Write-Host "  - Is PostgreSQL running and reachable?"
  Write-Host "  - Does NEXORA_DATABASE_URL point to an existing database/user?"
  Write-Host "  - Is Git installed with git-http-backend in 'git --exec-path'?"
  Write-Host "If you prefer an all-in-one local setup with PostgreSQL:"
  Write-Host "  docker compose up --build -d"
}
exit $code
