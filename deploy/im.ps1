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

$remoteCommand = 'sudo -n python3 -B - --environment ' + $stage
if ($releaseCommit) { $remoteCommand += ' --release ' + $releaseCommit.ToLowerInvariant() }
if ($Check) { $remoteCommand += ' --check' }

$deployScript = Join-Path $PSScriptRoot 'sta/redeploy.py'
Get-Content -LiteralPath $deployScript -Raw | ssh -o BatchMode=yes xudong@39.98.68.96 $remoteCommand
exit $LASTEXITCODE
