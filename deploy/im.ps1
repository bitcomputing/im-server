[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('sta', 'pre')]
    [string]$Environment,

    [ValidatePattern('\A[0-9a-f]{40}\z')]
    [string]$Release,

    [switch]$Current,

    [switch]$Check
)

$ErrorActionPreference = 'Stop'
$stage = $Environment.ToLowerInvariant()
if ($Current -and $Release) {
    throw 'Use either -Current or -Release.'
}
$releaseCommit = $Release
if (-not $Current -and -not $releaseCommit) {
    $branch = 'refs/heads/' + $stage + '^{commit}'
    $releaseCommit = git -C $PSScriptRoot rev-parse --verify --quiet $branch
    if ($LASTEXITCODE -ne 0 -or -not $releaseCommit) {
        throw "Local branch '$stage' was not found. Use -Release with a prepared commit, or -Current."
    }
    Write-Host "Using local branch '$stage' at $releaseCommit."
}

function Assert-StaSchemaVersion([string]$Commit) {
    # Check the selected commit, even when this checkout is on another branch.
    $files = git -C $PSScriptRoot ls-tree --full-tree --name-only "${Commit}:commons/dbcommons/sqls"
    if ($LASTEXITCODE -ne 0) { throw "Could not read STA migrations from $Commit." }
    $latest = $files | Where-Object { $_ -cmatch '^[0-9]{8}\.sql$' } | Sort-Object | Select-Object -Last 1
    if (-not $latest) { throw "No dated STA migrations found in $Commit." }
    $sql = git -C $PSScriptRoot show "${Commit}:sql/imserver.sql"
    if ($LASTEXITCODE -ne 0) { throw "Could not read STA initialization SQL from $Commit." }
    $versions = [regex]::Matches(($sql -join "`n"), "VALUES\(\s*'jimdb_version'\s*,\s*'([0-9]{8})'\s*\)")
    if ($versions.Count -ne 1) { throw 'Expected one jimdb_version in sql/imserver.sql.' }
    $version = $versions[0].Groups[1].Value
    if ("$version.sql" -ne $latest) {
        throw "STA schema mismatch in ${Commit}: sql/imserver.sql declares $version, latest migration is $latest. Update the initialization SQL before deployment."
    }
}

if ($stage -eq 'sta' -and $releaseCommit) {
    Assert-StaSchemaVersion $releaseCommit
}

$remoteCommand = 'sudo -n python3 -B - --environment ' + $stage
if ($releaseCommit) {
    $releaseCommit = $releaseCommit.ToLowerInvariant()
    $remoteCommand += ' --release ' + $releaseCommit
}

$deployScript = Join-Path $PSScriptRoot 'sta/redeploy.py'
$deployHost = 'xudong@39.98.68.96'
$sshOptions = @('-o', 'BatchMode=yes', '-o', 'ConnectTimeout=8')

function Invoke-RemoteDeploy([string]$Options) {
    Get-Content -LiteralPath $deployScript -Raw | ssh @sshOptions $deployHost ($remoteCommand + $Options)
}

function Initialize-ReleaseImage {
    $uploadName = '43chat-im-' + $stage + '-' + $releaseCommit + '-' + [guid]::NewGuid().ToString('N')
    $source = Join-Path ([IO.Path]::GetTempPath()) $uploadName
    $binary = Join-Path $source 'imserver'
    $remoteBundle = '/tmp/' + $uploadName + '.tar.gz'
    $uploaded = $false
    $worktreeCreated = $false
    $bundle = New-TemporaryFile
    try {
        Write-Host "Building IM from $releaseCommit for linux/amd64."
        git -C $PSScriptRoot worktree add --quiet --detach $source $releaseCommit
        if ($LASTEXITCODE -ne 0) { throw "Could not check out Git commit $releaseCommit." }
        $worktreeCreated = $true

        $goMod = Get-Content -LiteralPath (Join-Path $source 'go.mod') -Raw
        $goVersion = [regex]::Match($goMod, '(?m)^go ([0-9.]+)\s*$').Groups[1].Value
        if (-not $goVersion) { throw 'go.mod does not specify a Go version.' }
        $settings = @{ GOTOOLCHAIN = "go$goVersion"; GOOS = 'linux'; GOARCH = 'amd64'; CGO_ENABLED = '0' }
        $previous = @{}
        foreach ($key in $settings.Keys) { $previous[$key] = [Environment]::GetEnvironmentVariable($key) }
        Push-Location -LiteralPath $source
        try {
            foreach ($key in $settings.Keys) { [Environment]::SetEnvironmentVariable($key, $settings[$key]) }
            go build -mod=readonly -buildvcs=true -trimpath -ldflags '-s -w' -o $binary ./launcher
            if ($LASTEXITCODE -ne 0) { throw 'The Linux IM build failed.' }
        }
        finally {
            Pop-Location
            foreach ($key in $previous.Keys) { [Environment]::SetEnvironmentVariable($key, $previous[$key]) }
        }

        $files = @('imserver', "deploy/$stage")
        if ($stage -eq 'sta') { $files += 'sql/imserver.sql' }
        tar -czf $bundle.FullName -C $source @files
        if ($LASTEXITCODE -ne 0) { throw 'Could not package the IM release.' }
        $sha256 = (Get-FileHash -LiteralPath $bundle.FullName -Algorithm SHA256).Hash.ToLowerInvariant()
        $uploaded = $true
        scp -q @sshOptions $bundle.FullName ($deployHost + ':' + $remoteBundle)
        if ($LASTEXITCODE -ne 0) { throw 'Could not upload the IM release.' }
        Invoke-RemoteDeploy " --prepare $remoteBundle --archive-sha256 $sha256"
        if ($LASTEXITCODE -ne 0) { throw 'The deployment host could not prepare the IM image.' }
    }
    finally {
        if ($uploaded) {
            ssh @sshOptions $deployHost "rm -f -- $remoteBundle"
            if ($LASTEXITCODE -ne 0) { Write-Warning "Could not clean up temporary upload $remoteBundle." }
        }
        Remove-Item -LiteralPath $bundle.FullName
        if ($worktreeCreated) {
            if (Test-Path -LiteralPath $binary) { Remove-Item -LiteralPath $binary }
            git -C $PSScriptRoot worktree remove $source
            if ($LASTEXITCODE -ne 0) { Write-Warning "Could not remove temporary build worktree $source." }
        }
    }
}

if ($Check) {
    Invoke-RemoteDeploy ' --check'
} else {
    if ($releaseCommit) {
        $buildStatus = Invoke-RemoteDeploy ' --build-status'
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        if ($buildStatus -eq 'build') {
            Initialize-ReleaseImage
        } elseif ($buildStatus -ne 'ready') {
            throw 'The deployment host returned an invalid image status.'
        }
    }
    Invoke-RemoteDeploy ''
}
exit $LASTEXITCODE
