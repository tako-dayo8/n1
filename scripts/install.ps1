# One-liner installer for n1 (Windows PowerShell 5.1 & 7+)
# Usage:
#   powershell -ExecutionPolicy ByPass -c "irm https://github.com/tako-dayo8/n1/releases/latest/download/install.ps1 | iex"
#
# Environment variables:
#   N1_VERSION          - Version to install (default: latest; accepts latest, v0.1.0, or 0.1.0)
#   N1_HOME             - Installation root directory (default: $env:USERPROFILE\.n1)
#   N1_NO_MODIFY_PATH   - Set to 1 or true to pass --no-modify-path to `n1 setup`
#   N1_RELEASE_BASE_URL - Release base URL (default: https://github.com/tako-dayo8/n1/releases)

& {
    $ErrorActionPreference = 'Stop'
    Set-StrictMode -Version Latest

    # Suppress verbose download progress bars for faster Invoke-WebRequest in PS 5.1
    $ProgressPreference = 'SilentlyContinue'

    # Ensure TLS 1.2 is enabled for Windows PowerShell 5.1
    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    } catch {
        # Ignore on runtimes where ServicePointManager TLS configuration is managed by the OS
    }

    function Write-Info {
        param([string]$Message)
        Write-Host "n1-install: $Message"
    }

    function Get-TargetArch {
        $rawArch = $null
        try {
            $rawArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
        } catch {
            $rawArch = $null
        }

        if ([string]::IsNullOrWhiteSpace($rawArch)) {
            if (-not [string]::IsNullOrWhiteSpace($env:PROCESSOR_ARCHITEW6432)) {
                $rawArch = $env:PROCESSOR_ARCHITEW6432
            } else {
                $rawArch = $env:PROCESSOR_ARCHITECTURE
            }
        }

        if ([string]::IsNullOrWhiteSpace($rawArch)) {
            throw 'Unable to determine Windows CPU architecture.'
        }

        switch -Regex ($rawArch.Trim().ToLowerInvariant()) {
            '^(x64|amd64|x86_64)$' { return 'amd64' }
            '^(arm64|aarch64)$'    { return 'arm64' }
            default {
                throw "Unsupported Windows CPU architecture: '$rawArch'. Supported architectures are amd64 and arm64."
            }
        }
    }

    function Resolve-LatestVersion {
        param([string]$BaseUrl)

        $latestUrl = "$BaseUrl/latest"
        $response = Invoke-WebRequest -Uri $latestUrl -UseBasicParsing
        $baseResponse = $response.BaseResponse
        $finalUri = $null

        if ($null -ne $baseResponse) {
            if ($null -ne $baseResponse.PSObject.Properties['ResponseUri'] -and $null -ne $baseResponse.ResponseUri) {
                # Windows PowerShell 5.1 (HttpWebResponse)
                $finalUri = $baseResponse.ResponseUri.AbsoluteUri
            } elseif ($null -ne $baseResponse.PSObject.Properties['RequestMessage'] -and
                      $null -ne $baseResponse.RequestMessage -and
                      $null -ne $baseResponse.RequestMessage.RequestUri) {
                # PowerShell 7+ (HttpResponseMessage)
                $finalUri = $baseResponse.RequestMessage.RequestUri.AbsoluteUri
            }
        }

        if ([string]::IsNullOrWhiteSpace($finalUri) -or $finalUri -notmatch '/tag/([^/?#]+)') {
            throw "Failed to resolve latest n1 release tag from '$latestUrl' (final URL: '$finalUri')."
        }

        return $Matches[1]
    }

    function Assert-Sha256 {
        param(
            [string]$ArchivePath,
            [string]$ChecksumsPath,
            [string]$ArchiveName
        )

        $expectedHash = $null
        foreach ($line in @(Get-Content -LiteralPath $ChecksumsPath)) {
            if ([string]::IsNullOrWhiteSpace($line)) {
                continue
            }
            $trimmed = $line.Trim()
            if ($trimmed -match '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
                $lineHash = $Matches[1].ToLowerInvariant()
                $lineFile = $Matches[2].Trim()
                if ($lineFile -ceq $ArchiveName) {
                    $expectedHash = $lineHash
                    break
                }
            }
        }

        if ($null -eq $expectedHash) {
            throw "Checksum entry for '$ArchiveName' not found in SHA256SUMS.txt."
        }

        $actualHash = (Get-FileHash -LiteralPath $ArchivePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "SHA-256 checksum mismatch for '$ArchiveName' (expected $expectedHash, got $actualHash)."
        }
    }

    $arch = Get-TargetArch

    $baseUrl = if ([string]::IsNullOrWhiteSpace($env:N1_RELEASE_BASE_URL)) {
        'https://github.com/tako-dayo8/n1/releases'
    } else {
        $env:N1_RELEASE_BASE_URL.Trim()
    }
    $baseUrl = $baseUrl.TrimEnd('/')

    if ([string]::IsNullOrWhiteSpace($env:N1_HOME)) {
        if ([string]::IsNullOrWhiteSpace($env:USERPROFILE)) {
            throw 'USERPROFILE is not set; specify N1_HOME explicitly.'
        }
        $n1Home = Join-Path $env:USERPROFILE '.n1'
    } else {
        $n1Home = $env:N1_HOME.Trim()
    }
    if (-not [System.IO.Path]::IsPathRooted($n1Home)) {
        $n1Home = Join-Path (Get-Location).ProviderPath $n1Home
    }
    $n1Home = [System.IO.Path]::GetFullPath($n1Home)
    if ($n1Home.Length -gt 3) {
        $n1Home = $n1Home.TrimEnd('\', '/')
    }

    $rawVersion = if ([string]::IsNullOrWhiteSpace($env:N1_VERSION)) {
        'latest'
    } else {
        $env:N1_VERSION.Trim()
    }

    if ($rawVersion.ToLowerInvariant() -eq 'latest') {
        Write-Info 'Resolving latest n1 release...'
        $rawVersion = Resolve-LatestVersion -BaseUrl $baseUrl
    }

    $version = if ($rawVersion.StartsWith('v')) {
        $rawVersion.Substring(1)
    } else {
        $rawVersion
    }

    if ($version -notmatch '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$') {
        throw "Invalid n1 version: '$rawVersion'."
    }
    $tag = "v$version"

    $archiveName = "n1_${version}_windows_${arch}.zip"
    $archiveUrl = "$baseUrl/download/$tag/$archiveName"
    $checksumsUrl = "$baseUrl/download/$tag/SHA256SUMS.txt"

    $tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("n1-install-" + [System.Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tempDir -Force | Out-Null

    try {
        $archivePath = Join-Path $tempDir $archiveName
        $checksumsPath = Join-Path $tempDir 'SHA256SUMS.txt'

        Write-Info "Downloading n1 $tag (windows/$arch)..."
        Invoke-WebRequest -Uri $archiveUrl -OutFile $archivePath -UseBasicParsing
        Invoke-WebRequest -Uri $checksumsUrl -OutFile $checksumsPath -UseBasicParsing

        Write-Info 'Verifying SHA-256 checksum...'
        Assert-Sha256 -ArchivePath $archivePath -ChecksumsPath $checksumsPath -ArchiveName $archiveName

        $extractDir = Join-Path $tempDir 'extract'
        Expand-Archive -LiteralPath $archivePath -DestinationPath $extractDir -Force

        $extractedExe = Join-Path $extractDir 'n1.exe'
        if (-not (Test-Path -LiteralPath $extractedExe -PathType Leaf)) {
            throw "Archive '$archiveName' did not contain expected n1.exe binary."
        }

        $binDir = Join-Path $n1Home 'bin'
        New-Item -ItemType Directory -Path $binDir -Force | Out-Null

        $destExe = Join-Path $binDir 'n1.exe'
        $stagedExe = Join-Path $binDir (".n1.exe.tmp." + [System.Guid]::NewGuid().ToString('N'))

        try {
            Copy-Item -LiteralPath $extractedExe -Destination $stagedExe -Force
            Move-Item -LiteralPath $stagedExe -Destination $destExe -Force
        } finally {
            if (Test-Path -LiteralPath $stagedExe) {
                Remove-Item -LiteralPath $stagedExe -Force -ErrorAction SilentlyContinue
            }
        }

        Write-Info "Installed n1 $tag to $destExe"

        $noModifyPath = $false
        if (-not [string]::IsNullOrWhiteSpace($env:N1_NO_MODIFY_PATH)) {
            $flag = $env:N1_NO_MODIFY_PATH.Trim().ToLowerInvariant()
            if ($flag -eq '1' -or $flag -eq 'true') {
                $noModifyPath = $true
            }
        }

        $prevN1Home = $env:N1_HOME
        try {
            $env:N1_HOME = $n1Home
            $setupArgs = @('setup')
            if ($noModifyPath) {
                $setupArgs += '--no-modify-path'
            }

            $global:LASTEXITCODE = 0
            & $destExe @setupArgs
            if ($LASTEXITCODE -ne 0) {
                throw "n1 setup failed with exit code $LASTEXITCODE."
            }
        } finally {
            if ($null -eq $prevN1Home) {
                Remove-Item -Path Env:N1_HOME -ErrorAction SilentlyContinue
            } else {
                $env:N1_HOME = $prevN1Home
            }
        }
    } finally {
        if (Test-Path -LiteralPath $tempDir) {
            Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}
