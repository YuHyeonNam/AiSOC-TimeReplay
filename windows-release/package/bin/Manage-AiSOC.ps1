[CmdletBinding(SupportsShouldProcess = $true, ConfirmImpact = 'High')]
param(
    [Parameter(Mandatory)][ValidateSet('Start','Restart','Reset')][string]$Action,
    [switch]$ValidateOnly
)

$ErrorActionPreference = 'Stop'
$app = Join-Path $PSScriptRoot 'AiSOC'
$project = 'aisoc'
$label = "label=com.docker.compose.project=$project"
$docker = (Get-Command docker.exe -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty Source)
if (-not $docker) {
    $docker = @(
        (Join-Path $env:LOCALAPPDATA 'Programs\DockerDesktop\resources\bin\docker.exe'),
        (Join-Path $env:ProgramFiles 'Docker\Docker\resources\bin\docker.exe')
    ) | Where-Object { Test-Path -LiteralPath $_ -PathType Leaf } | Select-Object -First 1
}
if (-not $docker) {
    throw "Install Docker Desktop with the WSL 2 backend first. Installer: $(Join-Path $PSScriptRoot 'Install-Windows.ps1')"
}

function Invoke-Docker {
    param([string[]]$Arguments)
    & $docker @Arguments
    if ($LASTEXITCODE -ne 0) { throw "Docker command failed (exit $LASTEXITCODE): $($Arguments[0])" }
}

$context = Invoke-Docker @('context','show')
$endpoint = if ($env:DOCKER_HOST -and -not $env:DOCKER_CONTEXT) {
    $env:DOCKER_HOST
} else {
    Invoke-Docker @('context','inspect',$context,'--format','{{.Endpoints.docker.Host}}')
}
if ($endpoint -notin 'npipe:////./pipe/dockerDesktopLinuxEngine','npipe:////./pipe/docker_engine') {
    throw "Select a local Docker Desktop context before running AiSOC. Current endpoint: $endpoint"
}

$config = @('compose','-p',$project,'--project-directory',$app)
$localEnv = Join-Path $app '.env'
if (Test-Path -LiteralPath $localEnv -PathType Leaf) { $config += @('--env-file',$localEnv) }
$config += @(
    '--env-file',(Join-Path $PSScriptRoot 'deployment.env'),'--profile','full',
    '-f',(Join-Path $app 'docker-compose.yml'),
    '-f',(Join-Path $app 'infra\compose\docker-compose.windows-gpu.yml'),
    '-f',(Join-Path $app 'infra\compose\docker-compose.detection-content.yml')
)

if ($Action -eq 'Reset') {
    if (-not $PSCmdlet.ShouldProcess("Docker Desktop context '$context', Compose project '$project'",
        'Permanently remove AiSOC containers, volumes, networks, unused bundled images, and the extracted Ollama runtime, model, profile, and logs')) { return }
    $engine = Invoke-Docker @('info','--format','{{.OSType}}')
    if ($engine -ne 'linux') { throw 'Switch Docker Desktop to Linux containers first.' }
    $inventory = Get-Content -Raw -LiteralPath (Join-Path $PSScriptRoot 'image-inventory.json') | ConvertFrom-Json
    Invoke-Docker ($config + @('down','--volumes','--remove-orphans'))
    foreach ($resource in 'volume','network') {
        foreach ($name in @(Invoke-Docker @($resource,'ls','--filter',$label,'--format','{{.Name}}'))) {
            Invoke-Docker @($resource,'rm',$name)
        }
        if (@(Invoke-Docker @($resource,'ls','--filter',$label,'--format','{{.Name}}')).Count) {
            throw "One or more AiSOC $resource resources are still present."
        }
    }
    $remaining = @(Invoke-Docker @('ps','-aq','--filter',$label))
    if ($remaining.Count) { throw 'One or more AiSOC containers are still present.' }

    $installed = @{}
    foreach ($row in @(Invoke-Docker @('image','ls','--no-trunc','--format','{{.Repository}}:{{.Tag}} {{.ID}}'))) {
        $tag, $id = $row -split ' ', 2
        $installed[$tag] = $id
    }
    $imageFailures = [System.Collections.Generic.List[string]]::new()
    foreach ($image in $inventory) {
        if (-not $installed.ContainsKey($image.image)) { continue }
        if ($installed[$image.image] -ne $image.id) {
            Write-Warning "Keeping Docker image with a different ID: $($image.image)"
            continue
        }
        if (@(Invoke-Docker @('ps','-aq','--filter',"ancestor=$($image.id)")).Count) {
            Write-Warning "Keeping Docker image used by another container: $($image.image)"
            continue
        }
        try { Invoke-Docker @('image','rm',$image.image) }
        catch { $imageFailures.Add($image.image) }
    }

    $ollamaPrefix = (Join-Path $PSScriptRoot 'Ollama') + '\'
    foreach ($process in Get-Process -Name ollama,llama-server -ErrorAction SilentlyContinue) {
        if ($process.Path -and $process.Path.StartsWith($ollamaPrefix, [StringComparison]::OrdinalIgnoreCase)) {
            if (-not $process.HasExited) { Stop-Process -InputObject $process -ErrorAction Stop }
            Wait-Process -InputObject $process -Timeout 10 -ErrorAction SilentlyContinue
            if (!$process.HasExited) {
                throw "Reset stopped before file deletion because bundled Ollama process $($process.Id) is still running. Close it and rerun Reset.ps1."
            }
        }
    }
    foreach ($directory in @(
        (Join-Path $PSScriptRoot 'Ollama\v0.40.19'),
        (Join-Path $PSScriptRoot 'Ollama\models'),
        (Join-Path $PSScriptRoot 'Ollama\profile')
    )) {
        if (-not (Test-Path -LiteralPath $directory -PathType Container)) { continue }
        $entry = Get-Item -LiteralPath $directory -Force
        if ($entry.FullName -ne $directory -or ($entry.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Unexpected Ollama path: $directory"
        }
        $resolved = (Resolve-Path -LiteralPath $directory).Path
        if ($resolved -ne $directory -or (Split-Path -Parent $resolved) -ne (Join-Path $PSScriptRoot 'Ollama')) {
            throw "Unexpected Ollama path: $resolved"
        }
        try {
            Remove-Item -LiteralPath $resolved -Recurse -Force -ErrorAction Stop
        } catch {
            $failure = $_
            $target = if ($failure.TargetObject) { [string]$failure.TargetObject } else { $resolved }
            throw "Reset could not delete '$target'. Windows reported: $($failure.Exception.Message) [category: $($failure.CategoryInfo.Category); error ID: $($failure.FullyQualifiedErrorId)]. Access denied can indicate a file in use or insufficient file permissions."
        }
        if (Test-Path -LiteralPath $directory) { throw "Could not remove Ollama data: $directory" }
    }
    foreach ($log in @('server.out.log','server.err.log')) {
        $path = Join-Path $PSScriptRoot "Ollama\$log"
        if (Test-Path -LiteralPath $path -PathType Leaf) { Remove-Item -LiteralPath $path -Force }
    }
    if ($imageFailures.Count) { throw "Could not remove Docker images: $($imageFailures -join ', ')" }
    Write-Output 'AiSOC Docker resources and extracted Ollama runtime, model, profile, and logs were removed.'
    Write-Output 'The bundled Ollama installer remains in the package. Delete the package folder to remove it too.'
    return
}

if ($Action -eq 'Restart') {
    # Docker may be stopped. In that case the normal startup path brings it up.
    $previous = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try { $engine = & $docker info --format '{{.OSType}}' 2>$null; $running=$LASTEXITCODE -eq 0 }
    finally { $ErrorActionPreference = $previous }
    if ($running) {
        if ($engine -ne 'linux') { throw 'Switch Docker Desktop to Linux containers first.' }
        Invoke-Docker ($config + @('stop'))
    }
}

& (Join-Path $PSScriptRoot 'Start-Windows.ps1') -ValidateOnly:$ValidateOnly
