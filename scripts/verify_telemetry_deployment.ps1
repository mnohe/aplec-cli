[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Binary,
    [Parameter(Mandatory)][string]$EvidenceDirectory
)
$ErrorActionPreference = 'Stop'
$Binary = (Resolve-Path -LiteralPath $Binary).Path
$null = New-Item -ItemType Directory -Force -Path $EvidenceDirectory
$EvidenceDirectory = (Resolve-Path -LiteralPath $EvidenceDirectory).Path
$nonce = [guid]::NewGuid().ToString('N')
$service = 'aplec-acceptance-work1-' + $nonce
$store = Join-Path $EvidenceDirectory ('scratch-' + $nonce)
$launcher = Join-Path ([Environment]::GetFolderPath('UserProfile')) '.config/aplec/invoke-telemetry.ps1'
if (!(Test-Path -LiteralPath $launcher)) { throw 'Provisioned private telemetry sender is unavailable.' }
$priorService = $env:OTEL_SERVICE_NAME
$priorRegistration = $env:APLEC_DAEMON_DIR
$shellExecutable = (Get-Process -Id $PID).Path
try {
    $env:OTEL_SERVICE_NAME = $service
    $env:APLEC_DAEMON_DIR = Join-Path $EvidenceDirectory 'registrations'
    # The provisioned child decrypts its own existing ingestion credential.
    # Credentials are never returned, placed in argv or copied into evidence.
    & $shellExecutable -NoProfile -ExecutionPolicy Bypass -File $launcher -Executable $Binary store init --store $store --product OTEL > (Join-Path $EvidenceDirectory 'sender.json') 2> (Join-Path $EvidenceDirectory 'sender.stderr')
    if ($LASTEXITCODE) { throw 'The telemetry-enabled scratch operation failed; inspect retained sender diagnostics.' }
} finally {
    $env:OTEL_SERVICE_NAME = $priorService
    $env:APLEC_DAEMON_DIR = $priorRegistration
}
$pinned = @('-i','C:/Users/mn/.ssh/pve_s1_ed25519','-o','IdentitiesOnly=yes','-o','BatchMode=yes',
    '-o','StrictHostKeyChecking=yes','-o','ConnectTimeout=8','-o','UserKnownHostsFile=C:/Users/mn/.ssh/known_hosts_kvm')
function Read-Backend([string]$Guest, [string]$Url) {
    $command = if ($Guest -eq '114') {
        "sudo -n pct exec 114 -- docker exec grafana_grafana_1 wget -T 5 -qO- --header=Accept:application/json '$Url'"
    } else {
        "sudo -n pct exec 112 -- wget -T 5 -qO- '$Url'"
    }
    $raw = & ssh.exe @pinned ansible@192.168.16.50 $command
    if ($LASTEXITCODE) { return $null }
    return ($raw -join '')
}
$traceId = ''
$deadline = [DateTime]::UtcNow.AddSeconds(90)
do {
    $query = [Uri]::EscapeDataString('{service_name="' + $service + '"}')
    $raw = Read-Backend '112' ("http://192.168.15.249:3100/loki/api/v1/query_range?query=$query&limit=20&since=5m")
    if ($raw) {
        $logs = $raw | ConvertFrom-Json
        $traceId = @($logs.data.result | ForEach-Object {$_.stream.trace_id} | Where-Object {$_}) | Select-Object -First 1
        if ($traceId) { $raw | Set-Content -Encoding utf8NoBOM -LiteralPath (Join-Path $EvidenceDirectory 'loki.json'); break }
    }
    Start-Sleep -Seconds 2
} while ([DateTime]::UtcNow -lt $deadline)
if ($traceId -notmatch '^[0-9a-f]{32}$') { throw 'No correlated scratch operation appeared in Loki.' }
$query = [Uri]::EscapeDataString('aplec_operation_count_total{exported_job="' + $service + '",operation="aplec.cli.store",outcome="ok"}')
$metricsSeen = $false
do {
    $raw = Read-Backend '112' ("http://192.168.15.249:9090/api/v1/query?query=$query")
    if ($raw) {
        $metrics = $raw | ConvertFrom-Json
        if (@($metrics.data.result).Count -gt 0) {
            if ([double]$metrics.data.result[0].value[1] -lt 1) { throw 'Backend metric did not record the successful operation.' }
            $raw | Set-Content -Encoding utf8NoBOM -LiteralPath (Join-Path $EvidenceDirectory 'prometheus.json')
            $metricsSeen = $true
            break
        }
    }
    Start-Sleep -Seconds 2
} while ([DateTime]::UtcNow -lt $deadline)
if (!$metricsSeen) { throw 'The scratch operation metric was not retrieved from Prometheus.' }
$traceSeen = $false
do {
    $raw = Read-Backend '114' "http://192.168.15.74:3200/api/traces/$traceId"
    if ($raw -and $raw.Contains('aplec.cli.store') -and $raw.Contains($service)) {
        $null = $raw | ConvertFrom-Json
        $raw | Set-Content -Encoding utf8NoBOM -LiteralPath (Join-Path $EvidenceDirectory 'tempo.json')
        $traceSeen = $true
        break
    }
    Start-Sleep -Seconds 2
} while ([DateTime]::UtcNow -lt $deadline)
if (!$traceSeen) { throw 'The exact correlated trace was not retrieved from Tempo.' }
[pscustomobject]@{
    binary_sha256 = (Get-FileHash -LiteralPath $Binary -Algorithm SHA256).Hash.ToLowerInvariant()
    service = $service
    trace_id = $traceId
    operation = 'aplec.cli.store'
    metrics_backend_readback = $metricsSeen
    logs_backend_readback = $true
    trace_backend_readback = $traceSeen
    observed_at = [DateTime]::UtcNow.ToString('o')
} | ConvertTo-Json | Tee-Object -Variable result
$result | Set-Content -Encoding utf8NoBOM -LiteralPath (Join-Path $EvidenceDirectory 'result.json')
