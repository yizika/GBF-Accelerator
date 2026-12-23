[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Database,
    [Parameter(Mandatory)][ValidatePattern('^[a-fA-F0-9]{40}$')][string]$CsvSHA1
)
# DB-IP Country Lite publishes the digest of the uncompressed CSV.
# https://db-ip.com/db/download/ip-to-country-lite (CC BY 4.0).
$ErrorActionPreference = 'Stop'
$inputFile = [IO.File]::OpenRead((Resolve-Path -LiteralPath $Database).Path)
$csv = [IO.MemoryStream]::new()
$compressed = [IO.MemoryStream]::new()
try {
    $source = [IO.Compression.GZipStream]::new($inputFile, [IO.Compression.CompressionMode]::Decompress)
    try { $source.CopyTo($csv) } finally { $source.Dispose() }
    $csv.Position = 0
    if ((Get-FileHash -InputStream $csv -Algorithm SHA1).Hash -ne $CsvSHA1) { throw 'Unexpected DB-IP CSV digest' }
    $csv.Position = 0
    $reader = [IO.StreamReader]::new($csv)
    $gzip = [IO.Compression.GZipStream]::new($compressed, [IO.Compression.CompressionLevel]::Optimal, $true)
    $writer = [IO.StreamWriter]::new($gzip, [Text.UTF8Encoding]::new($false))
    $writer.NewLine = "`n"
    $rows = 0
    try {
        while (($line = $reader.ReadLine()) -ne $null) {
            if ($line -cmatch ',(HK|JP|DE|FR|NL|SG)$') {
                $writer.WriteLine($line)
                $rows++
            }
        }
    } finally { $reader.Dispose(); $writer.Dispose() }
    if (!$rows) { throw 'Missing region records' }
    $outputPath = Join-Path $PSScriptRoot '../engine/control/direct_regions.csv.gz'
    [IO.File]::WriteAllBytes($outputPath, $compressed.ToArray())
    Write-Output "Wrote $rows HK/JP/DE/FR/NL/SG ranges to $outputPath"
} finally { $inputFile.Dispose(); $csv.Dispose(); $compressed.Dispose() }
