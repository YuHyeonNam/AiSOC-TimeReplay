param(
    [ValidateSet('Auto', 'AcerVulkan', 'Custom')][string]$Profile,
    [switch]$StartAfterSetup
)

$ErrorActionPreference = 'Stop'
$bin = Join-Path $PSScriptRoot 'bin'
if (!(Test-Path -LiteralPath (Join-Path $bin 'Start-Ollama-GPU.ps1') -PathType Leaf)) {
    throw 'Run this script from the extracted AiSOC package.'
}
if (!$Profile) {
    Write-Host '1. GPU 자동 감지 사용'
    Write-Host '   패키지에 저장된 GPU 옵션을 비웁니다. Windows에 이미 저장한 환경 변수는 유지됩니다.'
    Write-Host '2. Vulkan 설정 저장 (Acer에서 확인한 값)'
    Write-Host '   Vulkan과 내장 GPU를 켜고 장치 0을 선택하는 설정을 저장합니다.'
    Write-Host '3. GPU 옵션 직접 선택'
    Write-Host '   Vulkan 사용 여부와 GPU 장치 번호 등을 직접 입력해 저장합니다.'
    Write-Host '   1~3번은 설정만 저장합니다. 적용하려면 이후 Start.ps1을 실행하세요.'
    Write-Host '4. GPU 자동 감지 실패 시 Vulkan 설정 후 AiSOC 시작'
    Write-Host '   Ollama 런타임과 모델이 먼저 풀려 있어야 합니다.'
    Write-Host '   Vulkan DLL을 옮기고 GPU를 확인한 뒤 장치 0을 선택해 AiSOC를 시작합니다.'
    Write-Host '   이 GPU 설정은 Windows 사용자 환경 변수에도 저장됩니다.'
    Write-Host 'Q. 설정을 저장하지 않고 취소'
    switch (Read-Host '선택 [1/2/3/4/Q]') {
        '1' { $Profile = 'Auto' }
        '2' { $Profile = 'AcerVulkan' }
        '3' { $Profile = 'Custom' }
        '4' { $Profile = 'AcerVulkan'; $StartAfterSetup = $true }
        'Q' { return }
        default { throw 'Choose 1, 2, 3, 4, or Q.' }
    }
}

$settings = [ordered]@{}
if ($Profile -eq 'AcerVulkan') {
    $settings['OLLAMA_VULKAN'] = '1'
    $settings['OLLAMA_IGPU_ENABLE'] = '1'
    $settings['GGML_VK_VISIBLE_DEVICES'] = '0'
    $settings['VK_LOADER_LAYERS_DISABLE'] = '~implicit~'
}
if ($Profile -eq 'Custom') {
    foreach ($name in @('OLLAMA_VULKAN', 'OLLAMA_IGPU_ENABLE')) {
        $value = (Read-Host "$name [0/1, Enter for default]").Trim()
        if ($value -and $value -notmatch '^[01]$') { throw "$name must be 0 or 1." }
        if ($value) { $settings[$name] = $value }
    }
    $devices = (Read-Host 'GGML_VK_VISIBLE_DEVICES [e.g. 0 or 0,1, Enter for default]').Trim()
    if ($devices -and $devices -notmatch '^\d+(,\d+)*$') { throw 'Enter comma-separated Vulkan device numbers.' }
    if ($devices) { $settings['GGML_VK_VISIBLE_DEVICES'] = $devices }
    $layers = (Read-Host 'Disable implicit Vulkan layers [Y/N, Enter for default]').Trim()
    if ($layers -and $layers -notmatch '^[YN]$') { throw 'Enter Y or N.' }
    if ($layers -eq 'Y') { $settings['VK_LOADER_LAYERS_DISABLE'] = '~implicit~' }
}

if ($StartAfterSetup) {
    if ($Profile -ne 'AcerVulkan') { throw 'StartAfterSetup requires the AcerVulkan profile.' }
    $start = Join-Path $PSScriptRoot 'Start.ps1'
    $runtime = Join-Path $bin 'Ollama\v0.40.19'
    $library = Join-Path $runtime 'lib\ollama'
    $runner = Join-Path $library 'llama-server.exe'
    foreach ($file in @($start, (Join-Path $runtime 'ollama.exe'), $runner)) {
        if (!(Test-Path -LiteralPath $file -PathType Leaf)) {
            throw "Required file missing: $file. Extract the bundled Ollama runtime and model first."
        }
    }
    if (!(Test-Path -LiteralPath (Join-Path $bin 'Ollama\models') -PathType Container)) {
        throw 'The bundled model store has not been extracted yet.'
    }
    $prefix = $runtime + '\'
    foreach ($process in Get-Process -Name 'ollama*','llama-server*' -ErrorAction SilentlyContinue) {
        if ($process.Path -and $process.Path.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)) {
            Stop-Process -InputObject $process -Force -ErrorAction Stop
            Wait-Process -InputObject $process -Timeout 10 -ErrorAction SilentlyContinue
            if (!$process.HasExited) { throw "Ollama process $($process.Id) is still running." }
        }
    }
    $vulkan = Join-Path $library 'vulkan'
    if (Test-Path -LiteralPath $vulkan -PathType Container) {
        Get-ChildItem -LiteralPath $vulkan -Filter '*.dll' -File |
            ForEach-Object { Move-Item -LiteralPath $_.FullName -Destination $library -Force }
    }
    if (!(Test-Path -LiteralPath (Join-Path $library 'ggml-vulkan.dll') -PathType Leaf)) {
        throw "Vulkan DLL is missing in '$library'."
    }
    & $runner --list-devices
    if ($LASTEXITCODE -ne 0) { throw 'Ollama device discovery failed.' }
    foreach ($name in $settings.Keys) {
        Set-Item -LiteralPath "Env:$name" -Value $settings[$name]
        [Environment]::SetEnvironmentVariable($name, $settings[$name], 'User')
    }
}

$path = Join-Path $bin 'ollama-gpu.json'
$temp = Join-Path $bin ('.ollama-gpu-' + [guid]::NewGuid().ToString('N') + '.tmp')
try {
    $settings | ConvertTo-Json -Compress | Set-Content -LiteralPath $temp -Encoding ascii
    Move-Item -LiteralPath $temp -Destination $path -Force
} finally {
    if (Test-Path -LiteralPath $temp -PathType Leaf) { Remove-Item -LiteralPath $temp -Force }
}
Write-Host "Saved GPU profile: $Profile. Run Start.ps1 to apply it."
if ($StartAfterSetup) {
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File $start
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}
