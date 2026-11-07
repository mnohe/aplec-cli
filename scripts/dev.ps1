param([ValidateSet('test', 'vet', 'build', 'fmt', 'all')][string]$Action = 'all')
$ErrorActionPreference = 'Stop'
$moduleRoot = Split-Path -Parent $PSScriptRoot
$repositoryRoot = Split-Path -Parent $moduleRoot
$localRoot = Join-Path $repositoryRoot '.local'
$localGo = Join-Path $localRoot 'go/bin/go.exe'
$goCommand = if (Test-Path -LiteralPath $localGo) { $localGo } else { (Get-Command go -ErrorAction Stop).Source }
$priorGoPath = $env:GOPATH
$priorGoCache = $env:GOCACHE
$priorToolchain = $env:GOTOOLCHAIN
Push-Location -LiteralPath $moduleRoot
try {
    $env:GOPATH = Join-Path $localRoot 'gopath'
    $env:GOCACHE = Join-Path $localRoot 'gocache'
    $env:GOTOOLCHAIN = 'local'
    $actions = if ($Action -eq 'all') { @('test', 'vet', 'build') } else { @($Action) }
    foreach ($step in $actions) {
        switch ($step) {
            'test' { & $goCommand test -count=1 -timeout 30m ./... }
            'vet' { & $goCommand vet ./... }
            'fmt' { & $goCommand fmt ./... }
            'build' { & $goCommand build -o bin/aplec.exe ./cmd/aplec }
        }
        if ($LASTEXITCODE -ne 0) { throw "Go $step failed with exit code $LASTEXITCODE" }
    }
} finally {
    $env:GOPATH = $priorGoPath
    $env:GOCACHE = $priorGoCache
    $env:GOTOOLCHAIN = $priorToolchain
    Pop-Location
}
