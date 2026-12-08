param([switch]$ValidateOnly)

$ErrorActionPreference = 'Stop'
& (Join-Path $PSScriptRoot 'bin\Manage-AiSOC.ps1') -Action Start -ValidateOnly:$ValidateOnly
