$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")

Write-Host "==> go test ./..."
go test ./...
if ($LASTEXITCODE -ne 0) { throw "go test failed" }

if (Test-Path "web/node_modules") {
  Write-Host "==> npm run build"
  Push-Location web
  npm run build
  $code = $LASTEXITCODE
  Pop-Location
  if ($code -ne 0) { throw "frontend build failed" }
} else {
  Write-Host "==> skipping frontend build (run: cd web; npm install)" -ForegroundColor Yellow
}

if ($env:NEXORA_TEST_DATABASE_URL) {
  Write-Host "==> integration tests"
  go test -count=1 -tags=integration ./tests -v
  if ($LASTEXITCODE -ne 0) { throw "integration tests failed" }
} else {
  Write-Host "==> skipping integration tests (set NEXORA_TEST_DATABASE_URL)" -ForegroundColor Yellow
}
