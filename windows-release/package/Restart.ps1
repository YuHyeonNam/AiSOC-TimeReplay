$ErrorActionPreference = 'Stop'
& (Join-Path $PSScriptRoot 'bin\Manage-AiSOC.ps1') -Action Restart
