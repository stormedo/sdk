param([Parameter(Mandatory)][string]$File)
$ErrorActionPreference = 'Stop'
$path = (Resolve-Path -LiteralPath $File).Path
$hash = (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash
"$(Split-Path -Leaf $path) SHA256 $hash" >> $env:GITHUB_STEP_SUMMARY
$status = if (Get-Command Get-MpComputerStatus -ErrorAction SilentlyContinue) {
    Get-MpComputerStatus -ErrorAction SilentlyContinue
}
if (!$status.AntivirusEnabled) {
    $message = 'Defender unavailable on this runner. Independent Windows review required before publishing.'
    Write-Output "::warning::$message"
    $message >> $env:GITHUB_STEP_SUMMARY
    if ($env:GITHUB_REF_TYPE -eq 'tag') { throw $message }
    return
}
Start-MpScan -ScanType CustomScan -ScanPath $path
if ((Get-MpThreatDetection | Where-Object { $_.Resources -like "*$path*" }) -or
    (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash -ne $hash) {
    throw 'Defender flagged or changed the Windows binary.'
}
"Defender scan completed with signatures $($status.AntivirusSignatureVersion). No detection reported." >> $env:GITHUB_STEP_SUMMARY
