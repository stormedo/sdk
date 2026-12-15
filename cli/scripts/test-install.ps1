param([Parameter(Mandatory)][string]$Directory)
$ErrorActionPreference = 'Stop'
$assets = (Resolve-Path -LiteralPath $Directory).Path
$version = (Get-Content -Raw package.json | ConvertFrom-Json).version
$installer = Join-Path $assets 'install.ps1'
$sandbox = New-Item -ItemType Directory -Path (Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid()))
$dest = Join-Path $sandbox.FullName '.local/bin/stormedo.exe'
function Invoke-WebRequest {
    param([switch]$UseBasicParsing, [string]$Uri, [string]$OutFile)
    $file = $Uri.Split('/')[-1]
    if ($Uri -cne "https://github.com/stormedo/sdk/releases/download/cli-v$version/$file") {
        throw 'Unexpected download URL.'
    }
    Copy-Item -LiteralPath (Join-Path $assets $file) -Destination $OutFile
    if ($corrupt) { [IO.File]::AppendAllText($OutFile, 'corrupt') }
}
$previousProfile = $env:USERPROFILE
try {
    $env:USERPROFILE = $sandbox.FullName
    $corrupt = $true
    try {
        & $installer
        throw 'Accepted a corrupt binary.'
    } catch {
        if ($_.Exception.Message -notlike '*checksum mismatch*') { throw }
    }
    if (Test-Path -LiteralPath $dest) { throw 'Corrupt file installed.' }
    $corrupt = $false
    & $installer
    if ((& $dest --version) -cne "stormedo $version") { throw 'Incorrect version.' }
    [IO.File]::WriteAllText($dest, 'existing')
    try {
        & $installer
        throw 'Existing file replaced.'
    } catch [IO.IOException] {}
    if ([IO.File]::ReadAllText($dest) -cne 'existing') { throw 'Existing file changed.' }
} finally {
    $env:USERPROFILE = $previousProfile
    Remove-Item -LiteralPath $sandbox.FullName -Recurse -Force
}
