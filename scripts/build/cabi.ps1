# 构建 Windows C-ABI 共享库（chaoxing.dll）与配套 C 头文件（chaoxing.h）。
# 前置公开工具要求：Go 1.26+ 与 MinGW-w64 gcc（CGO_ENABLED=1）。
param(
    [string]$OutDir = "",
    [switch]$ExternalSecretFont
)

$ErrorActionPreference = "Stop"
$RootDir = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
if ([string]::IsNullOrWhiteSpace($OutDir)) {
    $OutDir = Join-Path $RootDir "dist\cabi"
}
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$OutDir = (Resolve-Path $OutDir).Path

$ArgsList = @("build", "-buildmode=c-shared", "-ldflags=-s -w")
if ($ExternalSecretFont) {
    $ArgsList += @("-tags", "secretfont_external")
}
$OutDll = Join-Path $OutDir "chaoxing.dll"
$ArgsList += @("-o", $OutDll, "./cabi")

$HadCgoEnabled = Test-Path Env:CGO_ENABLED
$PrevCgoEnabled = $env:CGO_ENABLED
$ExitCode = 0
Push-Location $RootDir
try {
    $env:CGO_ENABLED = "1"
    & go @ArgsList
    $ExitCode = $LASTEXITCODE
} finally {
    if ($HadCgoEnabled) {
        $env:CGO_ENABLED = $PrevCgoEnabled
    } else {
        Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
    }
    Pop-Location
}
if ($ExitCode -ne 0) {
    exit $ExitCode
}

Copy-Item (Join-Path $RootDir "schema\bridge-v1.schema.json") (Join-Path $OutDir "bridge-v1.schema.json") -Force
if ($ExternalSecretFont) {
    Copy-Item (Join-Path $RootDir "internal\secretfont\secretfont_reference.bin.gz") (Join-Path $OutDir "secretfont_reference.bin.gz") -Force
}

Write-Host "构建完成："
Write-Host "  动态库: $OutDll"
Write-Host "  头文件: $(Join-Path $OutDir 'chaoxing.h')"
Write-Host "  契约:   $(Join-Path $OutDir 'bridge-v1.schema.json')"
