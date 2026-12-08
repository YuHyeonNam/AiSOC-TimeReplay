$ErrorActionPreference = 'Stop'

$dockerCandidates = @(
    (Join-Path $env:ProgramFiles 'Docker\Docker\resources\bin\docker.exe'),
    (Join-Path $env:LOCALAPPDATA 'Programs\DockerDesktop\resources\bin\docker.exe')
)
if ((Get-Command docker.exe -ErrorAction SilentlyContinue) -or ($dockerCandidates | Where-Object { Test-Path -LiteralPath $_ })) {
    Write-Output 'Docker Desktop is already installed. Run Start.ps1 from the package root.'
    return
}
if (-not (Get-Command winget.exe -ErrorAction SilentlyContinue)) {
    throw 'Install Docker Desktop for Windows using the official Docker link in the guide, then run Start.ps1 from the package root.'
}
winget install --id Docker.DockerDesktop --exact --source winget
if ($LASTEXITCODE -ne 0) { throw 'Docker Desktop installation failed. Check the installer output.' }
Write-Output 'Complete the Docker Desktop setup, then run Start.ps1 from the package root.'
