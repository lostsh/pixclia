# Install rawroom on Windows (PowerShell 5.1 or later):
#
#   irm https://raw.githubusercontent.com/lostsh/rawroom/main/install.ps1 | iex
#
# Downloads the release archive for this CPU, checks it against the
# release's checksums.txt, installs rawroom.exe and adds it to the user PATH.
#
# Environment:
#   RAWROOM_VERSION      release to install, e.g. v0.1.0 (default: latest)
#   RAWROOM_INSTALL_DIR  where to put rawroom.exe (default: %LOCALAPPDATA%\rawroom\bin)
#   RAWROOM_DOWNLOAD_URL base URL of the release files (default: GitHub releases)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$repo = 'lostsh/rawroom'
$version = if ($env:RAWROOM_VERSION) { $env:RAWROOM_VERSION } else { 'latest' }

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { throw "rawroom install: unsupported CPU $($env:PROCESSOR_ARCHITECTURE) (amd64 and arm64 are built)" }
}

if ($env:RAWROOM_DOWNLOAD_URL) {
    $base = $env:RAWROOM_DOWNLOAD_URL
} elseif ($version -eq 'latest') {
    $base = "https://github.com/$repo/releases/latest/download"
} else {
    $base = "https://github.com/$repo/releases/download/$version"
}

$archive = "rawroom_windows_$arch.zip"
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("rawroom-" + [System.Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Write-Host "Downloading $archive ($version)..."
    try {
        Invoke-WebRequest -UseBasicParsing "$base/$archive" -OutFile (Join-Path $tmp $archive)
    } catch {
        # Releases before v0.1.1 put the version in the archive name
        # (rawroom_0.1.0_windows_amd64.zip). Find the release's version (for
        # "latest", from the redirect to its tag) and try that name.
        $tag = $version
        if ($tag -eq 'latest' -and -not $env:RAWROOM_DOWNLOAD_URL) {
            $r = Invoke-WebRequest -UseBasicParsing -Method Head "https://github.com/$repo/releases/latest"
            $uri = if ($r.BaseResponse.ResponseUri) { $r.BaseResponse.ResponseUri } else { $r.BaseResponse.RequestMessage.RequestUri }
            $tag = ($uri.AbsoluteUri -split '/tag/')[-1]
        }
        if ($tag -notmatch '^v[0-9]') { throw }
        $archive = "rawroom_$($tag.Substring(1))_windows_$arch.zip"
        Invoke-WebRequest -UseBasicParsing "$base/$archive" -OutFile (Join-Path $tmp $archive)
    }
    Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')

    $line = Get-Content (Join-Path $tmp 'checksums.txt') | Where-Object { ($_ -split '\s+')[1] -eq $archive }
    if (-not $line) { throw "rawroom install: $archive is not listed in checksums.txt" }
    $want = ($line -split '\s+')[0]
    $got = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $archive)).Hash.ToLower()
    if ($got -ne $want) { throw "rawroom install: checksum mismatch for $archive" }

    Expand-Archive -Path (Join-Path $tmp $archive) -DestinationPath (Join-Path $tmp 'x') -Force
    $dir = if ($env:RAWROOM_INSTALL_DIR) { $env:RAWROOM_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'rawroom\bin' }
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    Copy-Item (Join-Path $tmp 'x\rawroom.exe') (Join-Path $dir 'rawroom.exe') -Force
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (($userPath -split ';') -notcontains $dir) {
    [Environment]::SetEnvironmentVariable('Path', (($userPath, $dir) -join ';').Trim(';'), 'User')
    $env:Path = "$env:Path;$dir"
    Write-Host "Added $dir to your user PATH (open a new terminal to use it everywhere)."
}
Write-Host "Installed $(& (Join-Path $dir 'rawroom.exe') version) to $dir\rawroom.exe"
