param(
    [string]$BasePackage,
    [string]$OutputDirectory = (Join-Path (Split-Path -Parent $PSScriptRoot) 'aisoc-release-output'),
    [switch]$CheckOnly
)

$ErrorActionPreference = 'Stop'
if (!$CheckOnly -and !$BasePackage) { throw 'Provide -BasePackage and its adjacent .sha256 file.' }
$arguments = @((Join-Path $PSScriptRoot 'windows-release\build.py'), '--output', $OutputDirectory)
if ($BasePackage) { $arguments += @('--base-package', $BasePackage) }
if ($CheckOnly) { $arguments += '--check-only' }
& python @arguments
exit $LASTEXITCODE
