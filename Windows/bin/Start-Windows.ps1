param([switch]$ValidateOnly)

$ErrorActionPreference = 'Stop'
& (Join-Path $PSScriptRoot 'Ensure-WebView2.ps1')
Import-Module (Join-Path $PSHOME 'Modules\Microsoft.PowerShell.Utility\Microsoft.PowerShell.Utility.psd1') -ErrorAction Stop
$packageRoot = $PSScriptRoot
$app = Join-Path $packageRoot 'AiSOC'
$archive = Join-Path $packageRoot 'aisoc-images.tar'
$dockerCli = (Get-Command docker.exe -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty Source)
if (-not $dockerCli) {
    $dockerCli = @(
        (Join-Path $env:ProgramFiles 'Docker\Docker\resources\bin\docker.exe'),
        (Join-Path $env:LOCALAPPDATA 'Programs\DockerDesktop\resources\bin\docker.exe')
    ) | Where-Object { Test-Path -LiteralPath $_ } | Select-Object -First 1
}
if (-not $dockerCli) { throw 'Docker CLI not found. Run Install-Windows.ps1 first.' }

function Get-LinuxEngine {
    $ErrorActionPreference = 'Continue'
    $engineType = & $dockerCli info --format '{{.OSType}}' 2>$null
    return ($LASTEXITCODE -eq 0 -and $engineType -eq 'linux')
}

if (-not (Get-LinuxEngine)) {
    & $dockerCli desktop start --detach
    foreach ($attempt in 1..30) {
        if (Get-LinuxEngine) { break }
        Start-Sleep -Seconds 2
    }
    if (-not (Get-LinuxEngine)) { throw 'Docker Desktop Linux engine is unavailable. Check WSL 2 and the Docker Desktop status.' }
}

$inventory = Get-Content -Raw -LiteralPath (Join-Path $packageRoot 'image-inventory.json') | ConvertFrom-Json
function Get-MissingImages {
    $ErrorActionPreference = 'Continue'
    foreach ($entry in $inventory) {
        $actual = & $dockerCli image inspect --format '{{.Id}}' $entry.image 2>$null
        if ($LASTEXITCODE -ne 0 -or $actual -ne $entry.id) { $entry.image }
    }
}

if (@(Get-MissingImages).Count) {
    Write-Output 'Verifying and importing the bundled Linux container images.'
    $digest = ((Get-Content -LiteralPath (Join-Path $packageRoot 'aisoc-images.sha256') -TotalCount 1) -split '\s+')[0]
    if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ine $digest) { throw 'AiSOC image archive checksum mismatch.' }
    & $dockerCli image load --input $archive
    if ($LASTEXITCODE -ne 0 -or @(Get-MissingImages).Count) { throw 'One or more AiSOC images could not be loaded.' }
}

$localEnv = Join-Path $app '.env'
if (-not (Test-Path -LiteralPath $localEnv)) {
    $pendingEnv = Join-Path $app ('.env-' + [guid]::NewGuid().ToString('N') + '.tmp')
    $envContainer = & $dockerCli create --pull never --user 0 --env AISOC_REPO_ROOT=/work --entrypoint python aisoc-local/api:v22.2.0-search-r3 /work/scripts/ensure_env.py
    if ($LASTEXITCODE -ne 0 -or $envContainer -notmatch '^[a-f0-9]{64}$') {
        throw 'Could not create the AiSOC environment generator.'
    }
    try {
        & $dockerCli start -a $envContainer
        if ($LASTEXITCODE -ne 0) { throw 'Could not generate the local AiSOC environment.' }
        & $dockerCli cp "${envContainer}:/work/.env" $pendingEnv
        if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $pendingEnv -PathType Leaf) -or (Get-Item -LiteralPath $pendingEnv).Length -eq 0) {
            throw 'Could not save the generated AiSOC environment.'
        }
        Move-Item -LiteralPath $pendingEnv -Destination $localEnv -ErrorAction Stop
    } finally {
        if (Test-Path -LiteralPath $pendingEnv -PathType Leaf) { Remove-Item -LiteralPath $pendingEnv -Force }
        & $dockerCli rm $envContainer | Out-Null
    }
}

Push-Location $app
try {
    $compose = @(
        'compose', '-p', 'aisoc', '--env-file', '.env', '--env-file', '../deployment.env', '--profile', 'full',
        '-f', 'docker-compose.yml', '-f', 'infra/compose/docker-compose.windows-gpu.yml',
        '-f', 'infra/compose/docker-compose.detection-content.yml'
    )
    & $dockerCli @compose config --quiet
    if ($LASTEXITCODE -ne 0) { throw 'Invalid AiSOC Compose configuration.' }
    if ($ValidateOnly) {
        $composeConfig = & $dockerCli @compose config --format json | ConvertFrom-Json
        if ($LASTEXITCODE -ne 0) { throw 'Could not inspect the Full Compose configuration.' }
        $hostMounts = @($composeConfig.services.PSObject.Properties | ForEach-Object { $_.Value.volumes } | Where-Object type -eq bind)
        if ($hostMounts.Count) { throw 'The Full configuration contains unexpected host bind mounts.' }
        if ($composeConfig.services.api.image -ne 'aisoc-local/api:v22.2.0-search-r3') { throw 'Unexpected AiSOC API image.' }
        if ($composeConfig.services.agents.image -ne 'aisoc-local/agents:v22.2.0-copilot-r1') { throw 'Unexpected AiSOC Agents image.' }
        Write-Output 'First-run checks passed: WebView2, Linux Docker images, local .env and Full Compose configuration.'
        return
    }
    & (Join-Path $packageRoot 'Start-Ollama-GPU.ps1')
    & $dockerCli @compose up -d --pull never --no-build --wait --wait-timeout 300
    if ($LASTEXITCODE -ne 0) {
        & $dockerCli @compose ps -a
        throw 'AiSOC did not become ready.'
    }
    & $dockerCli @compose exec -T api python -m app.scripts.bootstrap_admin
    if ($LASTEXITCODE -ne 0) { throw 'AiSOC administrator bootstrap failed.' }
    foreach ($attempt in 1..20) {
        try {
            $ready = Invoke-RestMethod -Uri 'http://127.0.0.1:8081/readyz' -TimeoutSec 4
            if ($ready.kafka) { break }
        } catch { $ready = $null }
        Start-Sleep -Seconds 2
    }
    if (-not $ready -or -not $ready.kafka) { throw 'The AiSOC ingest service is not ready.' }
    $gatewayProbe = @'
import json, os, sys, urllib.request
body = {"model": "aisoc-copilot", "messages": [{"role": "user", "content": "Reply OK only."}], "max_tokens": 8}
try:
    request = urllib.request.Request("http://127.0.0.1:4000/v1/chat/completions", data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json", "Authorization": "Bearer " + os.environ["LITELLM_MASTER_KEY"]})
    with urllib.request.urlopen(request, timeout=60) as response:
        content = json.load(response)["choices"][0]["message"]["content"]
    if not content or not content.strip():
        raise ValueError("empty model response")
except Exception as exc:
    print("Gateway inference failed:", type(exc).__name__, file=sys.stderr)
    sys.exit(1)
'@
    $gatewayProbe | & $dockerCli @compose exec -T litellm python -
    if ($LASTEXITCODE -ne 0) { throw 'AiSOC started, but the local GPU model did not answer through LiteLLM. See the LiteLLM and Ollama logs.' }
    Write-Output 'AiSOC GPU inference confirmed through the LiteLLM gateway.'
    Write-Output 'AiSOC console: http://127.0.0.1:3000'
    Write-Output "Time Replay: $(Join-Path (Split-Path -Parent $packageRoot) 'TimeReplay\TimeReplay.exe')"
} finally {
    Pop-Location
}
