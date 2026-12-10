[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('sta', 'pre')]
    [string]$Environment,

    [ValidatePattern('\A[0-9a-f]{40}\z')]
    [string]$Release,

    [switch]$Check
)

$ErrorActionPreference = 'Stop'
$remoteCommand = 'sudo -n python3 -B - --environment ' + $Environment.ToLowerInvariant()
if ($Release) { $remoteCommand += ' --release ' + $Release.ToLowerInvariant() }
if ($Check) { $remoteCommand += ' --check' }

$deployScript = Join-Path $PSScriptRoot 'sta/redeploy.py'
Get-Content -LiteralPath $deployScript -Raw | ssh -o BatchMode=yes xudong@39.98.68.96 $remoteCommand
exit $LASTEXITCODE
