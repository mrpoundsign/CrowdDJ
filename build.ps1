<#
.SYNOPSIS
    CrowdDJ Windows build runner - executes build.sh inside WSL.
.DESCRIPTION
    Builds the CrowdDJ Windows GUI binary in WSL using MinGW-w64 and CGO with -H windowsgui.
.EXAMPLE
    .\build.ps1
    .\build.ps1 test
    .\build.ps1 screenshots
    .\build.ps1 clean
#>
param(
    [string]$Target = "win"
)

$ErrorActionPreference = "Stop"

$scriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$drive = $scriptDir.Substring(0, 1).ToLower()
$rest = $scriptDir.Substring(2) -replace '\\', '/'
$wslPath = "/mnt/$drive$rest"

Write-Host "==> Running CrowdDJ build in WSL ($Target)..." -ForegroundColor Cyan
wsl -e bash -lc "cd '$wslPath' && chmod +x ./build.sh && ./build.sh $Target"

if ($LASTEXITCODE -ne 0) {
    Write-Error "WSL build failed with exit code $LASTEXITCODE"
    exit $LASTEXITCODE
}
