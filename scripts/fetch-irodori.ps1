param(
    [string]$Version = "v0.2.1-win.3",
    [string]$ExpectedZipSha256 = "c5e0f0058c84f342160b2e2ac945dff994888909c3b5fe65390ad7eb5eed438a",
    [string]$Repo = "AppleNectar/irodori-cpu-windows",
    [switch]$Force
)

$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
$outDir = Join-Path $repoRoot "internal\embedded\bin"
$outGz = Join-Path $outDir "irodori-cpu-windows.exe.gz"
$metaPath = Join-Path $outDir "meta.json"

New-Item -ItemType Directory -Force -Path $outDir | Out-Null

if (-not $Force -and (Test-Path $outGz) -and (Test-Path $metaPath)) {
    try {
        $meta = Get-Content -Raw -Path $metaPath | ConvertFrom-Json
        if ($meta.version -eq $Version -and $meta.zip_sha256 -eq $ExpectedZipSha256.ToLower()) {
            Write-Host "[fetch-irodori] Already up to date ($Version): $outGz"
            exit 0
        }
    } catch {
        # Re-fetch on corrupt metadata
    }
}

$verNoV = $Version.TrimStart("v")
$assetName = "irodori-cpu-windows-$verNoV-windows-x64.zip"
$url = "https://github.com/$Repo/releases/download/$Version/$assetName"

$tmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("irodori-fetch-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $tmpDir | Out-Null

try {
    $zipPath = Join-Path $tmpDir $assetName
    Write-Host "[fetch-irodori] Downloading $url ..."
    & curl.exe -fSL --retry 3 --retry-delay 2 -o $zipPath $url
    if ($LASTEXITCODE -ne 0) {
        throw "curl failed with exit code $LASTEXITCODE"
    }

    $actualZipSha = (Get-FileHash -Algorithm SHA256 -Path $zipPath).Hash.ToLower()
    if ($ExpectedZipSha256 -and ($actualZipSha -ne $ExpectedZipSha256.ToLower())) {
        throw "SHA-256 mismatch for $assetName`n  expected: $($ExpectedZipSha256.ToLower())`n  actual:   $actualZipSha"
    }
    Write-Host "[fetch-irodori] Verified zip SHA-256: $actualZipSha"

    $extractDir = Join-Path $tmpDir "extracted"
    Expand-Archive -Path $zipPath -DestinationPath $extractDir -Force

    $exeFile = Get-ChildItem -Path $extractDir -Recurse -Filter "irodori-cpu-windows.exe" | Select-Object -First 1
    if (-not $exeFile) {
        $exeFile = Get-ChildItem -Path $extractDir -Recurse -Filter "*.exe" | Select-Object -First 1
    }
    if (-not $exeFile) {
        throw "No .exe binary found inside $assetName"
    }

    $exeSha = (Get-FileHash -Algorithm SHA256 -Path $exeFile.FullName).Hash.ToLower()
    $exeSize = $exeFile.Length

    Write-Host "[fetch-irodori] Compressing $($exeFile.Name) ($exeSize bytes) -> $outGz ..."
    $tmpGz = "$outGz.tmp"
    $inStream = [System.IO.File]::OpenRead($exeFile.FullName)
    try {
        $outStream = [System.IO.File]::Create($tmpGz)
        try {
            $gzStream = New-Object System.IO.Compression.GZipStream($outStream, [System.IO.Compression.CompressionLevel]::Optimal)
            try {
                $inStream.CopyTo($gzStream)
            } finally {
                $gzStream.Dispose()
            }
        } finally {
            $outStream.Dispose()
        }
    } finally {
        $inStream.Dispose()
    }
    Move-Item -Force -Path $tmpGz -Destination $outGz

    $gzSize = (Get-Item $outGz).Length
    $metaObj = [ordered]@{
        repo       = $Repo
        version    = $Version
        asset      = $assetName
        zip_sha256 = $actualZipSha
        exe_sha256 = $exeSha
        exe_size   = $exeSize
        gz_size    = $gzSize
    }
    $metaJson = $metaObj | ConvertTo-Json -Depth 4
    [System.IO.File]::WriteAllText($metaPath, $metaJson + "`n", (New-Object System.Text.UTF8Encoding($false)))

    Write-Host "[fetch-irodori] Ready: $Version (raw=$exeSize bytes, gz=$gzSize bytes, exe_sha256=$exeSha)"
} finally {
    if (Test-Path $tmpDir) {
        Remove-Item -Recurse -Force $tmpDir -ErrorAction SilentlyContinue
    }
}
