[CmdletBinding(SupportsShouldProcess = $true, ConfirmImpact = 'High')]
param()

$ErrorActionPreference = 'Stop'
& (Join-Path $PSScriptRoot 'bin\Manage-AiSOC.ps1') -Action Reset @PSBoundParameters
