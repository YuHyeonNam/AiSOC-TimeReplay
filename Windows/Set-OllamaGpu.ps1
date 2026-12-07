param([ValidateSet('Auto', 'AcerVulkan', 'Custom')][string]$Profile)

$ErrorActionPreference = 'Stop'
$bin = Join-Path $PSScriptRoot 'bin'
if (!(Test-Path -LiteralPath (Join-Path $bin 'Start-Ollama-GPU.ps1') -PathType Leaf)) {
    throw 'Run this script from the extracted AiSOC package.'
}
if (!$Profile) {
    Write-Host '1. Auto detection'
    Write-Host '2. Acer Vulkan preset'
    Write-Host '3. Enter Vulkan options'
    Write-Host 'Q. Cancel'
    switch (Read-Host 'GPU setup [1/2/3/Q]') {
        '1' { $Profile = 'Auto' }
        '2' { $Profile = 'AcerVulkan' }
        '3' { $Profile = 'Custom' }
        'Q' { return }
        default { throw 'Choose 1, 2, 3, or Q.' }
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

$path = Join-Path $bin 'ollama-gpu.json'
$temp = Join-Path $bin ('.ollama-gpu-' + [guid]::NewGuid().ToString('N') + '.tmp')
try {
    $settings | ConvertTo-Json -Compress | Set-Content -LiteralPath $temp -Encoding ascii
    Move-Item -LiteralPath $temp -Destination $path -Force
} finally {
    if (Test-Path -LiteralPath $temp -PathType Leaf) { Remove-Item -LiteralPath $temp -Force }
}
Write-Host "Saved GPU profile: $Profile. Run Start.ps1 to apply it."
