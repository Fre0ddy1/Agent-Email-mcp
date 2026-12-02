$ErrorActionPreference = "Stop"

# Ensure Go is on PATH in fresh shells
$goCandidates = @(
    (Join-Path $env:USERPROFILE ".local\go-toolchain\go\bin"),
    "C:\Program Files\Go\bin",
    (Join-Path $env:USERPROFILE "go\bin")
)
foreach ($p in $goCandidates) {
    if ((Test-Path $p) -and ($env:Path -notlike "*$p*")) {
        $env:Path = "$p;$env:Path"
    }
}

$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
    Write-Host "==> [1/7] Checking web dependencies..." -ForegroundColor Cyan
    if (-not (Test-Path "web\node_modules")) {
        npm --prefix web ci
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    }

    Write-Host "==> [2/7] Running web lint..." -ForegroundColor Cyan
    npm --prefix web run lint
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> [3/7] Running web typecheck..." -ForegroundColor Cyan
    npm --prefix web run typecheck
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> [4/7] Running web unit tests..." -ForegroundColor Cyan
    npm --prefix web run test
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> [5/7] Building web bundle..." -ForegroundColor Cyan
    npm --prefix web run build
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> [6/7] Running go vet & staticcheck..." -ForegroundColor Cyan
    go vet ./cmd/... ./internal/... ./web
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    go run honnef.co/go/tools/cmd/staticcheck@latest ./cmd/... ./internal/... ./web
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> [7/7] Running go test & go build..." -ForegroundColor Cyan
    go test ./cmd/... ./internal/... ./web -count=1
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    go build -o mailmcp.exe ./cmd/mailmcp
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> All checks PASSED." -ForegroundColor Green
} finally {
    Pop-Location
}
