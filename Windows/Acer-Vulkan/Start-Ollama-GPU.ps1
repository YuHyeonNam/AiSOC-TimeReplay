$ErrorActionPreference = 'Stop'
$version = '0.40.19'
$digest = '0114b9f103d783b96f14390cf7f11d0fa360040b3ee9941f370fdee503cca308'
$model = 'llama3.2:3b-instruct-q4_K_M'
$root = Join-Path $PSScriptRoot 'Ollama'
$runtime = Join-Path $root "v$version"
$library = Join-Path $runtime 'lib\ollama'
$ollama = Join-Path $runtime 'ollama.exe'
$endpoint = 'http://127.0.0.1:11435'
$archive = Join-Path $root "ollama-v$version-win-x64.zip"
$managed = @(Get-Process -Name ollama -ErrorAction SilentlyContinue | Where-Object { $_.Path -ieq $ollama })
function Test-OllamaPortInUse {
    [bool]([Net.NetworkInformation.IPGlobalProperties]::GetIPGlobalProperties().GetActiveTcpListeners() |
        Where-Object Port -eq 11435 | Select-Object -First 1)
}
if (-not $managed -and (Test-OllamaPortInUse)) {
    throw 'Port 11435 is in use by another process. Stop the previous AiSOC Ollama instance before starting this package.'
}

if (-not (Test-Path -LiteralPath $ollama -PathType Leaf)) {
    New-Item -Path $root -ItemType Directory -Force | Out-Null
    if (-not (Test-Path -LiteralPath $archive -PathType Leaf) -or
        (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash -ine $digest) {
        throw 'Bundled Ollama runtime ZIP is missing or corrupt. Extract the package again.'
    }
    $staging = Join-Path $root ([Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $staging | Out-Null
    & tar.exe -xf $archive -C $staging
    $extracted = Join-Path $staging 'ollama.exe'
    $vulkan = Join-Path $staging 'lib\ollama\vulkan\ggml-vulkan.dll'
    if ($LASTEXITCODE -ne 0 -or -not (Test-Path -LiteralPath $extracted -PathType Leaf) -or
        -not (Test-Path -LiteralPath $vulkan -PathType Leaf)) {
        throw "Ollama extraction failed. See $staging."
    }
    $gpuNames = @(Get-CimInstance Win32_VideoController -ErrorAction SilentlyContinue | ForEach-Object { $_.Name })
    if (($gpuNames -match 'Radeon') -and -not ($gpuNames -match 'NVIDIA')) {
        $stagedLibrary = Join-Path $staging 'lib\ollama'
        Get-ChildItem -LiteralPath (Join-Path $stagedLibrary 'vulkan') -Filter '*.dll' -File |
            ForEach-Object { Move-Item -LiteralPath $_.FullName -Destination $stagedLibrary -Force }
        if (-not (Test-Path -LiteralPath (Join-Path $stagedLibrary 'ggml-vulkan.dll') -PathType Leaf)) {
            throw "Failed to prepare Vulkan libraries. See $staging."
        }
    }
    [IO.Directory]::Move($staging, $runtime)
}

$modelDir = Join-Path $root 'models'
if (-not (Test-Path -LiteralPath $modelDir)) {
    $seed = Join-Path $root 'model-3b.tar'
    if ((Get-FileHash -LiteralPath $seed -Algorithm SHA256).Hash -ine 'c8164fff839e3c7db5bf408f46e8ba67d0264f0b4e626aefa82fe922a3274c93') { throw 'Bundled model archive is corrupt.' }
    $stage = Join-Path $root ([Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $stage | Out-Null
    & tar.exe -xf $seed -C $stage
    if ($LASTEXITCODE -ne 0) { throw "Model extraction failed: $stage" }
    [IO.Directory]::Move($stage, $modelDir)
}

$profile = Join-Path $root 'profile'
New-Item -Path $profile -ItemType Directory -Force | Out-Null
$ollamaEnvironment = @{
    USERPROFILE = $profile
    OLLAMA_HOST = '127.0.0.1:11435'
    OLLAMA_MODELS = Join-Path $root 'models'
    OLLAMA_VULKAN = '1'
    OLLAMA_IGPU_ENABLE = '1'
    GGML_VK_VISIBLE_DEVICES = '0'
    VK_LOADER_LAYERS_DISABLE = '~implicit~'
}
$previousEnvironment = @{}
foreach ($name in $ollamaEnvironment.Keys) {
    $previousEnvironment[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}
$newProcess = $null
try {
    # Ollama resolves its key directory via the child process's Windows profile path.
    foreach ($name in $ollamaEnvironment.Keys) {
        [Environment]::SetEnvironmentVariable($name, $ollamaEnvironment[$name], 'Process')
    }
    if (-not $managed) {
        if (Test-OllamaPortInUse) { throw 'Port 11435 is still in use. Close the process using it before starting AiSOC.' }
        $newProcess = Start-Process -FilePath $ollama -ArgumentList 'serve' -WorkingDirectory $runtime -WindowStyle Hidden -PassThru `
            -RedirectStandardOutput (Join-Path $root 'server.out.log') `
            -RedirectStandardError (Join-Path $root 'server.err.log')
    }
    $runningVersion = $null
    foreach ($attempt in 1..30) {
        try { $runningVersion = (Invoke-RestMethod "$endpoint/api/version" -TimeoutSec 2).version } catch {}
        if ($runningVersion) { break }
        if ($newProcess -and $newProcess.HasExited) { break }
        Start-Sleep -Seconds 1
    }
    if ($runningVersion -ne $version) {
        throw "Ollama v$version did not start. See $(Join-Path $root 'server.err.log')."
    }

    $available = (Invoke-RestMethod "$endpoint/api/tags" -TimeoutSec 5).models
    if ($model -notin @($available | ForEach-Object { $_.name })) {
        throw 'The local 3B model was not registered. Check the bundled model store.'
    }
    Write-Output 'Checking 3B inference and GPU use.'
    $probe = @{ model = $model; messages = @(@{ role = 'user'; content = 'Reply OK.' })
                stream = $false; keep_alive = '5m'; options = @{ num_predict = 8 } } | ConvertTo-Json -Depth 5
    $reply = Invoke-RestMethod "$endpoint/api/chat" -Method Post -Body $probe -ContentType 'application/json' -TimeoutSec 180
    $active = (Invoke-RestMethod "$endpoint/api/ps" -TimeoutSec 5).models | Where-Object { $_.name -eq $model } | Select-Object -First 1
    if (-not $reply.done -or -not $reply.message.content -or -not $active -or [int64]$active.size_vram -le 0) {
        throw "The 3B model did not confirm GPU inference. Check the GPU driver and $(Join-Path $root 'server.err.log')."
    }
    $gpuMiB = [Math]::Round([int64]$active.size_vram / 1MB)
    Write-Output "GPU inference verified ($gpuMiB MiB loaded on GPU)."
    & $ollama ps
} catch {
    if ($newProcess -and -not $newProcess.HasExited) { Stop-Process -Id $newProcess.Id -ErrorAction SilentlyContinue }
    throw
} finally {
    foreach ($name in $previousEnvironment.Keys) {
        if ($null -eq $previousEnvironment[$name]) {
            Remove-Item -LiteralPath "Env:$name" -ErrorAction SilentlyContinue
        } else {
            [Environment]::SetEnvironmentVariable($name, $previousEnvironment[$name], 'Process')
        }
    }
}
