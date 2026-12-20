param(
  [Parameter(Mandatory=$true)][string]$Directory,
  [switch]$Lifecycle
)
$ErrorActionPreference='Stop'
$Directory=(Resolve-Path -LiteralPath $Directory).Path
$meta=Get-Content -Raw -LiteralPath (Join-Path $Directory 'desktop-pc.json') | ConvertFrom-Json
$asset=@($meta.artifacts | Where-Object { $_.platform -eq 'windows' -and $_.type -eq 'msi' })
if ($asset.Count -ne 1 -or $asset[0].name -cne "dotway-$($meta.version)-windows-amd64.msi") {throw 'Expected a single Windows x64 MSI'}
$asset=$asset[0]
$msi=Join-Path $Directory $asset.name
if ((Get-FileHash $msi).Hash -ne $asset.sha256 -or (Get-Item $msi).Length -ne $asset.bytes) {throw 'MSI hash or size mismatch'}
$work=Join-Path $env:TEMP ('dotway-verify-'+[guid]::NewGuid())
[void][IO.Directory]::CreateDirectory($work)
function Invoke-DotwayMsi([string]$Options,[string]$Name) {
  $log=Join-Path $work "$Name.log"
  $p=Start-Process -FilePath "$env:SystemRoot\System32\msiexec.exe" -Wait -PassThru -ArgumentList "$Options /qn /norestart /l*v ""$log"""
  if ($p.ExitCode -ne 0) {throw "$Name failed ($($p.ExitCode)), see $log"}
}
function Test-DotwayFiles([string]$Base) {
  $payload=Get-Content -Raw -LiteralPath (Join-Path $Base 'payload.json') | ConvertFrom-Json
  if ($payload.revision -cne $meta.revision -or $payload.version -cne $meta.version -or $payload.files.Count -ne 4) {throw 'Unexpected installed payload'}
  foreach ($file in $payload.files) {
    if ($file.name -cnotin @('dotway.exe','dotway-agent.exe','THIRD_PARTY_NOTICES.txt','CORE_THIRD_PARTY_NOTICES.txt')) {throw 'Unexpected file'}
    $path=Join-Path $Base $file.name
    if ((Get-FileHash $path).Hash -ne $file.sha256 -or (Get-Item $path).Length -ne $file.bytes) {throw 'Installed file mismatch'}
  }
  if ((Get-Content (Join-Path $Base 'VERSION') -Raw).Trim() -ne $meta.version) {throw 'Unexpected VERSION'}
  if ((Get-Item (Join-Path $Base 'dotway.exe')).VersionInfo.ProductVersion -ne $meta.version) {throw 'Incorrect desktop resource version'}
  $desktopVersion=& (Join-Path $Base 'dotway.exe') --version | Out-String
  if ($desktopVersion.Trim() -ne "dotway-desktop $($meta.version) windows/amd64") {throw 'Incorrect Wails version'}
  $agentVersion=& (Join-Path $Base 'dotway-agent.exe') version
  if ($LASTEXITCODE -ne 0 -or $agentVersion -ne "dotway-agent $($meta.version)") {throw 'Incorrect Agent version'}
}
$image=Join-Path $work 'image'
Invoke-DotwayMsi "/a ""$msi"" TARGETDIR=""$image""" 'extract'
$desktop=@(Get-ChildItem -Path $image -Recurse -Filter 'dotway.exe')
if ($desktop.Count -ne 1) {throw 'Expected one desktop executable'}
Test-DotwayFiles $desktop[0].DirectoryName
Write-Output "Verified administrative image and binary versions for $($meta.version)"
if ($Lifecycle) {
  $target=Join-Path $env:ProgramFiles 'Dotway'
  $profileDir=Join-Path $env:APPDATA 'Dotway'
  if ($env:GITHUB_ACTIONS -ne 'true' -or $env:RUNNER_ENVIRONMENT -ne 'github-hosted' -or (Test-Path $target) -or (Test-Path $profileDir) -or (Test-Path "$env:ProgramData\Dotway") -or (Test-Path 'HKCU:\Software\Dotway')) {throw 'Lifecycle tests require an empty GitHub-hosted Windows runner'}
  [void][IO.Directory]::CreateDirectory($profileDir)
  $canary=Join-Path $profileDir 'fixture.txt'
  Set-Content $canary ([guid]::NewGuid().ToString())
  $hash=(Get-FileHash $canary).Hash
  Invoke-DotwayMsi "/i ""$msi""" 'install'
  try {
    Test-DotwayFiles $target
    foreach ($dir in 'Config','Logs','Updates') {if (!(Test-Path "$env:ProgramData\Dotway\$dir")) {throw 'Missing machine folder'}}
    Remove-Item -LiteralPath (Join-Path $target 'VERSION')
    Invoke-DotwayMsi "/fa ""$msi""" 'repair'
    Test-DotwayFiles $target
  } finally {
    Invoke-DotwayMsi "/x ""$msi""" 'uninstall'
  }
  if ((Test-Path "$target\dotway.exe") -or (Test-Path "$target\dotway-agent.exe") -or (Get-FileHash $canary).Hash -ne $hash) {throw 'Unexpected uninstall outcome'}
  Write-Output 'Install, repair, removal and profile retention passed'
}
Remove-Item -LiteralPath $work -Recurse -Force
