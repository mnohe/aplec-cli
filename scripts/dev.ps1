param([ValidateSet('test', 'vet', 'build', 'fmt', 'all')][string]$Action = 'all')
$ErrorActionPreference = 'Stop'
$moduleRoot = Split-Path -Parent $PSScriptRoot
$localRoot = Join-Path $moduleRoot '.local'
$localGo = Join-Path $localRoot 'go/bin/go.exe'
$goCommand = if (Test-Path -LiteralPath $localGo) { $localGo } else { (Get-Command go -ErrorAction Stop).Source }
$priorGoPath = $env:GOPATH
$priorGoCache = $env:GOCACHE
$priorToolchain = $env:GOTOOLCHAIN
$priorPath = $env:PATH
Push-Location -LiteralPath $moduleRoot
try {
    $env:GOPATH = Join-Path $localRoot 'gopath'
    $env:GOCACHE = Join-Path $localRoot 'gocache'
    $env:GOTOOLCHAIN = 'local'
    $env:PATH = (Split-Path -Parent $goCommand) + [IO.Path]::PathSeparator + $env:PATH
    $actions = if ($Action -eq 'all') { @('test', 'vet', 'build') } else { @($Action) }
    foreach ($step in $actions) {
        switch ($step) {
            'test' { & $goCommand test -count=1 -timeout 30m ./... }
            'vet' { & $goCommand vet ./... }
            'fmt' { & $goCommand fmt ./... }
            'build' {
                New-Item -ItemType Directory -Force (Join-Path $localRoot 'bin') | Out-Null
                & $goCommand build -o .local/bin/ ./cmd/...
                if ($LASTEXITCODE -ne 0) { throw "Go build failed with exit code $LASTEXITCODE" }
            }
        }
        if ($LASTEXITCODE -ne 0) { throw "Go $step failed with exit code $LASTEXITCODE" }
    }
} finally {
    $env:GOPATH = $priorGoPath
    $env:GOCACHE = $priorGoCache
    $env:GOTOOLCHAIN = $priorToolchain
    $env:PATH = $priorPath
    Pop-Location
}

