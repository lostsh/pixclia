# Install pixclia on Windows (PowerShell 5.1 or later):
#
#   irm https://raw.githubusercontent.com/lostsh/pixclia/main/install.ps1 | iex
#
# Downloads the release archive for this CPU, checks it against the
# release's checksums.txt, installs pixclia.exe and adds it to the user PATH.
#
# Environment:
#   PIXCLIA_VERSION      release to install, e.g. v0.1.0 (default: latest)
#   PIXCLIA_INSTALL_DIR  where to put pixclia.exe (default: %LOCALAPPDATA%\pixclia\bin)
#   PIXCLIA_DOWNLOAD_URL base URL of the release files (default: GitHub releases)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$repo = 'lostsh/pixclia'
$version = if ($env:PIXCLIA_VERSION) { $env:PIXCLIA_VERSION } else { 'latest' }

$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { 'amd64' }
    'ARM64' { 'arm64' }
    default { throw "pixclia install: unsupported CPU $($env:PROCESSOR_ARCHITECTURE) (amd64 and arm64 are built)" }
}

if ($env:PIXCLIA_DOWNLOAD_URL) {
    $base = $env:PIXCLIA_DOWNLOAD_URL
} elseif ($version -eq 'latest') {
    $base = "https://github.com/$repo/releases/latest/download"
} else {
    $base = "https://github.com/$repo/releases/download/$version"
}

$archive = "pixclia_windows_$arch.zip"
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("pixclia-" + [System.Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Write-Host "Downloading $archive ($version)..."
    try {
        Invoke-WebRequest -UseBasicParsing "$base/$archive" -OutFile (Join-Path $tmp $archive)
    } catch {
        # Releases before v0.1.1 put the version in the archive name
        # (pixclia_0.1.0_windows_amd64.zip). Find the release's version (for
        # "latest", from the redirect to its tag) and try that name.
        $tag = $version
        if ($tag -eq 'latest' -and -not $env:PIXCLIA_DOWNLOAD_URL) {
            $r = Invoke-WebRequest -UseBasicParsing -Method Head "https://github.com/$repo/releases/latest"
            $uri = if ($r.BaseResponse.ResponseUri) { $r.BaseResponse.ResponseUri } else { $r.BaseResponse.RequestMessage.RequestUri }
            $tag = ($uri.AbsoluteUri -split '/tag/')[-1]
        }
        if ($tag -notmatch '^v[0-9]') { throw }
        $archive = "pixclia_$($tag.Substring(1))_windows_$arch.zip"
        Invoke-WebRequest -UseBasicParsing "$base/$archive" -OutFile (Join-Path $tmp $archive)
    }
    Invoke-WebRequest -UseBasicParsing "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')

    $line = Get-Content (Join-Path $tmp 'checksums.txt') | Where-Object { ($_ -split '\s+')[1] -eq $archive }
    if (-not $line) { throw "pixclia install: $archive is not listed in checksums.txt" }
    $want = ($line -split '\s+')[0]
    $got = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $archive)).Hash.ToLower()
    if ($got -ne $want) { throw "pixclia install: checksum mismatch for $archive" }

    Expand-Archive -Path (Join-Path $tmp $archive) -DestinationPath (Join-Path $tmp 'x') -Force
    $dir = if ($env:PIXCLIA_INSTALL_DIR) { $env:PIXCLIA_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'pixclia\bin' }
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    Copy-Item (Join-Path $tmp 'x\pixclia.exe') (Join-Path $dir 'pixclia.exe') -Force
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if (($userPath -split ';') -notcontains $dir) {
    [Environment]::SetEnvironmentVariable('Path', (($userPath, $dir) -join ';').Trim(';'), 'User')
    $env:Path = "$env:Path;$dir"
    Write-Host "Added $dir to your user PATH (open a new terminal to use it everywhere)."
}
Write-Host "Installed $(& (Join-Path $dir 'pixclia.exe') version) to $dir\pixclia.exe"
