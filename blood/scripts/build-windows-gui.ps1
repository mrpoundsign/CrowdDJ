# Builds the native Windows D3D12/DirectWrite CrowdDJ-blood.exe.
# Prerequisites on Windows:
#   - Blood v0.0.28 installed (install.ps1 from https://github.com/anomalyco/blood/releases)
#   - Visual Studio Build Tools (C++ desktop workload + Windows 10/11 SDK) + LLVM/Clang 16+
$ErrorActionPreference = "Stop"

$RootDir = Resolve-Path (Join-Path $PSScriptRoot "..\..")
$BloodDir = Join-Path $RootDir "blood"
$OutBin = Join-Path $RootDir "build\bin\CrowdDJ-blood.exe"
$OutManifest = Join-Path $RootDir "build\bin\plugin.json"
$StageDir = "C:\Users\mrpou\Documents\Projects\Builds\CrowdDJ\rewrite_crowddj_blood"
$SrcMirror = Join-Path $StageDir "_src"

New-Item -ItemType Directory -Force -Path (Split-Path $OutBin) | Out-Null
New-Item -ItemType Directory -Force -Path $StageDir | Out-Null

# Keep Linux and Windows .blood/ caches separate by building from a clean NTFS mirror.
if (Get-Command robocopy -ErrorAction SilentlyContinue) {
    robocopy $BloodDir $SrcMirror /MIR /XD .blood target /NFL /NDL /NJH /NJS /NC /NS | Out-Null
    if ($LASTEXITCODE -ge 8) { throw "robocopy failed with exit code $LASTEXITCODE" }
} else {
    $SrcMirror = $BloodDir
}

# Resolve blood.exe from PATH or fall back to standard Windows install path.
$BloodExe = $null
$BloodCmd = Get-Command blood -ErrorAction SilentlyContinue
if ($BloodCmd) {
    $BloodExe = $BloodCmd.Source
} elseif ($env:LOCALAPPDATA) {
    $Fallback = Join-Path $env:LOCALAPPDATA "Programs\Blood\bin\blood.exe"
    if (Test-Path $Fallback) {
        $BloodExe = $Fallback
    }
}
if (-not $BloodExe) {
    $UserFallback = "C:\Users\mrpou\AppData\Local\Programs\Blood\bin\blood.exe"
    if (Test-Path $UserFallback) {
        $BloodExe = $UserFallback
    } else {
        throw "Could not locate blood.exe on PATH or under %LOCALAPPDATA%\Programs\Blood\bin\blood.exe"
    }
}

Push-Location $SrcMirror
try {
    Write-Host "==> Using Blood: $BloodExe"
    Write-Host "==> Fetching verified Blood dependencies..."
    & $BloodExe pkg fetch
    if ($LASTEXITCODE -ne 0) { throw "blood pkg fetch failed with exit code $LASTEXITCODE" }
    Write-Host "==> Building CrowdDJ-blood.exe (Windows D3D12 + DirectWrite + winmm)..."
    & $BloodExe build --release cdj-desktop -o (Join-Path $StageDir "CrowdDJ-blood.exe")
    if ($LASTEXITCODE -ne 0) { throw "blood build failed with exit code $LASTEXITCODE" }
} finally {
    Pop-Location
}

Copy-Item -Force (Join-Path $StageDir "CrowdDJ-blood.exe") $OutBin

$PluginJson = Join-Path $RootDir "plugin.json"
if (Test-Path $PluginJson) {
    Copy-Item -Force $PluginJson (Join-Path $StageDir "plugin.json")
    Copy-Item -Force $PluginJson $OutManifest
}

# Copy optional local runtime DLLs if present next to build/bin.
Get-ChildItem (Join-Path $RootDir "build\bin") -Filter "*.dll" -ErrorAction SilentlyContinue | ForEach-Object {
    Copy-Item -Force $_.FullName (Join-Path $StageDir $_.Name)
}

Write-Host "Built:  $OutBin"
Write-Host "Staged: $(Join-Path $StageDir 'CrowdDJ-blood.exe')"
Write-Host "Run it with: & '$(Join-Path $StageDir 'CrowdDJ-blood.exe')'"
