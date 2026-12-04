param([string]$Archive, [string]$OrtSDK, [string]$ModelDirectory)

$ErrorActionPreference = 'Stop'
$asset = 'audio-v0.9.5-lib-windows-x64-cpu-portable.zip'
$sha256 = '0CCA326B8A58A81D4646531D7086C34C8E2E829246EF6015602156588D13857D'
$vswhere = Join-Path ${env:ProgramFiles(x86)} 'Microsoft Visual Studio/Installer/vswhere.exe'
$vs = & $vswhere -latest -products '*' -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath
if (!$vs) { throw 'MSVC x64 Build Tools are required to build the Demucs worker.' }
$vars = Join-Path $vs 'VC/Auxiliary/Build/vcvars64.bat'
$destination = Join-Path $PSScriptRoot '../../resources/windows-amd64/demucs'
if (!$ModelDirectory) {
    $ModelDirectory = Join-Path $destination '.runtime/automix-models'
}
$work = Join-Path ([IO.Path]::GetTempPath()) ('mygo-demucs-build-' + [guid]::NewGuid())
New-Item -ItemType Directory -Path $work | Out-Null

function Get-ModelAsset($Name, $Hash, $Urls) {
    $bundled = Join-Path $PSScriptRoot $Name
    $cached = Join-Path $ModelDirectory $Name
    $target = Join-Path $work $Name
    if (Test-Path -LiteralPath $bundled) {
        Copy-Item -LiteralPath $bundled -Destination $target
    } elseif (Test-Path -LiteralPath $cached) {
        Copy-Item -LiteralPath $cached -Destination $target
    } else {
        if (!$Urls -or $Urls.Count -eq 0) {
            throw "Missing bundled model asset $Name."
        }
        $LASTEXITCODE = 1
        foreach ($url in $Urls) {
            curl.exe -fsSL --retry 2 --connect-timeout 15 --max-time 180 -o $target $url
            if (!$LASTEXITCODE) { break }
        }
        if ($LASTEXITCODE) { throw "Could not download $Name." }
    }
    if ((Get-FileHash -LiteralPath $target -Algorithm SHA256).Hash -ne $Hash) {
        throw "SHA-256 verification failed for $Name."
    }
}

try {
    if (!$Archive) {
        $Archive = Join-Path $work $asset
        curl.exe -fsSL --retry 2 --connect-timeout 15 -o $Archive "https://github.com/0xShug0/audio.cpp/releases/download/v0.9.5/$asset"
        if ($LASTEXITCODE) { throw 'Could not download the audio.cpp SDK.' }
    }
    if ((Get-FileHash -LiteralPath $Archive -Algorithm SHA256).Hash -ne $sha256) {
        throw 'The audio.cpp SDK failed SHA-256 verification.'
    }
    tar.exe -xf $Archive -C $work include/audiocpp.h libs/audiocpp.lib
    if ($LASTEXITCODE) { throw 'Could not extract the audio.cpp SDK.' }
    if (!$OrtSDK) {
        $OrtSDK = Join-Path $work 'ort-sdk.nupkg'
        curl.exe -fsSL --retry 2 --connect-timeout 15 -o $OrtSDK 'https://api.nuget.org/v3-flatcontainer/microsoft.ml.onnxruntime/1.27.0/microsoft.ml.onnxruntime.1.27.0.nupkg'
        if ($LASTEXITCODE) { throw 'Could not download the ONNX Runtime SDK.' }
    }
    if ((Get-FileHash -LiteralPath $OrtSDK -Algorithm SHA256).Hash -ne 'C725E8CEFDFE4DE08BEFB9F79B3F218C162439CDCDB97CBBB5192888D58EA669') {
        throw 'The ONNX Runtime SDK failed SHA-256 verification.'
    }
    tar.exe -xf $OrtSDK -C $work build/native/include
    if ($LASTEXITCODE) { throw 'Could not extract the ONNX Runtime headers.' }

    $chordRev = 'musetric/chordmini-onnx/resolve/8ab85fc0f61439900cd07ac21257a43eac57075c'
    Get-ModelAsset 'linkseg_9c.onnx' 'C05E16D17A6850741C3927E4466290BD49850465937193047CD6AE43E2EF3700' @()
    Get-ModelAsset 'chordnet.onnx' '1FAEE8E1CF168300AFE0F47517E76836AC200C3841B0FB430FAD7DFEA5AD6394' @(
        "https://huggingface.co/$chordRev/chordnet.onnx?download=true",
        "https://hf-mirror.com/$chordRev/chordnet.onnx?download=true"
    )
    Get-ModelAsset 'cqt-plan.bin' 'C31F0A6FD2D582D753BE6628B5DAECDEE58ACBA53CBA93B2BC2B5C75DEE2BA48' @(
        "https://huggingface.co/$chordRev/cqt-plan.bin?download=true",
        "https://hf-mirror.com/$chordRev/cqt-plan.bin?download=true"
    )

    foreach ($src in 'worker.cpp', 'ort_shared.h', 'beat.h', 'structure.h', 'chord.h', 'models.rc', 'worker.manifest') {
        Copy-Item -LiteralPath (Join-Path $PSScriptRoot $src) -Destination $work
    }
    @"
@echo off
call "$vars" >NUL
if errorlevel 1 exit /b %errorlevel%
rc /nologo /fo models.res models.rc
if errorlevel 1 exit /b %errorlevel%
cl /nologo /std:c++20 /utf-8 /EHsc /O2 /MT /W4 /DAUDIOCPP_USE_DLL /I include /I build/native/include worker.cpp models.res /Fe:mygo-demucs.exe /link libs/audiocpp.lib delayimp.lib /DELAYLOAD:audiocpp.dll /MANIFEST:EMBED /MANIFESTINPUT:worker.manifest
"@ | Set-Content -LiteralPath (Join-Path $work 'build.cmd') -Encoding ascii
    Push-Location $work
    try {
        cmd.exe /d /c build.cmd
        if ($LASTEXITCODE) { throw 'Could not build the Demucs worker.' }
    } finally { Pop-Location }
    New-Item -ItemType Directory -Path $destination -Force | Out-Null
    Copy-Item -LiteralPath (Join-Path $work 'mygo-demucs.exe') -Destination $destination
    $runtimeDir = Join-Path $destination 'native-v1'
    if (Test-Path -LiteralPath $runtimeDir) {
        Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'THIRD-PARTY.txt') -Destination $runtimeDir -Force
    }
} finally {
    if ((Resolve-Path -LiteralPath $work).Path -eq $work) {
        Remove-Item -LiteralPath $work -Recurse -Force
    }
}
