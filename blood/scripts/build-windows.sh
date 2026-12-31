#!/usr/bin/env bash
set -euo pipefail

# WSL wrapper for building the native Windows D3D12/DirectWrite CrowdDJ-blood.exe.
# Mirrors blood/ to NTFS so Linux and Windows .blood/ caches stay isolated, invokes
# Windows blood.exe cleanly (with stdin redirected from /dev/null), and stages
# CrowdDJ-blood.exe + plugin.json into both build/bin/ and Windows Builds/.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BLOOD_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
ROOT_DIR="$(cd "$BLOOD_DIR/.." && pwd)"
OUT_DIR="$ROOT_DIR/build/bin"
STAGE_WSL="/mnt/c/Users/mrpou/Documents/Projects/Builds/CrowdDJ/rewrite_crowddj_blood"
STAGE_WIN='C:\Users\mrpou\Documents\Projects\Builds\CrowdDJ\rewrite_crowddj_blood'
SRC_WSL="$STAGE_WSL/_src"
SRC_WIN="$STAGE_WIN\\_src"

mkdir -p "$OUT_DIR" "$SRC_WSL"

echo "==> Mirroring blood/ to NTFS ($SRC_WSL)..."
if command -v rsync >/dev/null 2>&1; then
    rsync -a --delete --exclude='.blood' --exclude='target' "$BLOOD_DIR/" "$SRC_WSL/"
else
    rm -rf "$SRC_WSL"
    mkdir -p "$SRC_WSL"
    cp -a "$BLOOD_DIR/." "$SRC_WSL/"
    rm -rf "$SRC_WSL/.blood" "$SRC_WSL/target"
fi

echo "==> Building CrowdDJ-blood.exe via Windows blood.exe..."
if command -v powershell.exe >/dev/null 2>&1; then
    PS_CMD="\$ErrorActionPreference = 'Stop'; \$cmd = Get-Command blood -ErrorAction SilentlyContinue; \$b = if (\$cmd) { \$cmd.Source } else { \$null }; if (-not \$b -and \$env:LOCALAPPDATA) { \$b = Join-Path \$env:LOCALAPPDATA 'Programs\\Blood\\bin\\blood.exe' }; if (-not \$b -or -not (Test-Path \$b)) { \$b = 'C:\\Users\\mrpou\\AppData\\Local\\Programs\\Blood\\bin\\blood.exe' }; if (-not (Test-Path \$b)) { throw 'blood.exe not found on PATH or under %LOCALAPPDATA%\\Programs\\Blood\\bin\\blood.exe' }; Set-Location -LiteralPath '$SRC_WIN'; & \$b pkg fetch; if (\$LASTEXITCODE -ne 0) { exit \$LASTEXITCODE }; & \$b build --release cdj-desktop -o '$STAGE_WIN\\CrowdDJ-blood.exe'; if (\$LASTEXITCODE -ne 0) { exit \$LASTEXITCODE }"
    powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "$PS_CMD" < /dev/null
elif command -v cmd.exe >/dev/null 2>&1; then
    cmd.exe /c "set \"B=blood\" && where blood >nul 2>nul || set \"B=%LOCALAPPDATA%\\Programs\\Blood\\bin\\blood.exe\" && cd /d \"$SRC_WIN\" && \"%B%\" pkg fetch && \"%B%\" build --release cdj-desktop -o \"$STAGE_WIN\\CrowdDJ-blood.exe\"" < /dev/null
else
    echo "ERROR: neither powershell.exe nor cmd.exe found on PATH." >&2
    exit 1
fi

echo "==> Staging artifacts..."
cp -f "$STAGE_WSL/CrowdDJ-blood.exe" "$OUT_DIR/CrowdDJ-blood.exe"
cp -f "$STAGE_WSL/CrowdDJ-blood.exe" "$OUT_DIR/CrowdDJ.exe"
cp -f "$STAGE_WSL/CrowdDJ-blood.exe" "$STAGE_WSL/CrowdDJ.exe"
if [ -f "$ROOT_DIR/plugin.json" ]; then
    cp -f "$ROOT_DIR/plugin.json" "$STAGE_WSL/plugin.json"
    cp -f "$ROOT_DIR/plugin.json" "$OUT_DIR/plugin.json"
fi

# Copy any local runtime DLLs present in build/bin/ alongside the staged exe.
for dll in "$OUT_DIR"/*.dll; do
    [ -f "$dll" ] && cp -f "$dll" "$STAGE_WSL/"
done

echo "Built:  $OUT_DIR/CrowdDJ-blood.exe (and $OUT_DIR/CrowdDJ.exe)"
echo "Staged: $STAGE_WSL/CrowdDJ-blood.exe (and $STAGE_WSL/CrowdDJ.exe)"
