$ErrorActionPreference = 'Stop'
$arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$name = switch ($arch) {
    'AMD64' { 'stormedo-win32-x64.exe' }
    'ARM64' { 'stormedo-win32-arm64.exe' }
    default { throw 'Unsupported CPU. Use manual setup.' }
}
$base = 'https://github.com/stormedo/sdk/releases/download/cli-v@VERSION@'
$sums = @'
@SHA256SUMS@
'@
$expected = $sums -split '\r?\n' | Where-Object { $_.EndsWith("  $name") }
if (!$expected) { throw 'No verified build for this platform.' }
$dest = Join-Path $env:USERPROFILE '.local\bin'
[void][IO.Directory]::CreateDirectory($dest)
$path = Join-Path $dest 'stormedo.exe'
$tmp = Join-Path $dest ([IO.Path]::GetRandomFileName())
try {
    Invoke-WebRequest -UseBasicParsing -Uri "$base/$name" -OutFile $tmp
    if ((Get-FileHash -LiteralPath $tmp -Algorithm SHA256).Hash -ne $expected.Split(' ')[0]) {
        throw 'Stormedo checksum mismatch. Installation stopped.'
    }
    [IO.File]::Move($tmp, $path)
    Write-Output 'Installed. Run & "$HOME\.local\bin\stormedo.exe" init in your server application.'
} finally {
    if (Test-Path -LiteralPath $tmp) { Remove-Item -LiteralPath $tmp }
}
