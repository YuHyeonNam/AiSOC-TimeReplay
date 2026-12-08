$ErrorActionPreference = 'Stop'

function Get-WebView2RuntimeVersion {
    $id = '{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}'
    foreach ($path in @(
        "HKLM:\SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\$id",
        "HKLM:\SOFTWARE\Microsoft\EdgeUpdate\Clients\$id",
        "HKCU:\SOFTWARE\Microsoft\EdgeUpdate\Clients\$id"
    )) {
        $value = (Get-ItemProperty -LiteralPath $path -Name pv -ErrorAction SilentlyContinue).pv
        $version = $null
        if ([version]::TryParse($value, [ref]$version) -and $version -gt [version]'0.0.0.0') {
            return $version
        }
    }
}

$version = Get-WebView2RuntimeVersion
if ($version) {
    Write-Output "WebView2 Runtime $version is available."
    return
}

Write-Output 'Installing Microsoft Edge WebView2 Runtime for Time Replay.'
$installer = Join-Path $PSScriptRoot 'MicrosoftEdgeWebview2Setup.exe'
$signature = Get-AuthenticodeSignature -LiteralPath $installer
if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notmatch '(?:^|,\s*)O=Microsoft Corporation(?:,|$)') {
    throw 'The bundled WebView2 installer does not have a valid Microsoft signature.'
}
$process = Start-Process -FilePath $installer -ArgumentList '/silent','/install' -WindowStyle Hidden -Wait -PassThru
if ($process.ExitCode -ne 0) {
    throw "WebView2 Runtime installation failed (exit $($process.ExitCode))."
}
foreach ($attempt in 1..10) {
    $version = Get-WebView2RuntimeVersion
    if ($version) {
        Write-Output "WebView2 Runtime $version is available."
        return
    }
    Start-Sleep -Seconds 1
}
throw 'WebView2 Runtime installation finished but Windows does not report an installed version.'
