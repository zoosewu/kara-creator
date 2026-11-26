# 在 Windows 上直接執行 AI worker（不用 Docker）時的環境準備。可以重複執行；更新程式（git pull）後也再執行一次。
# 已經裝好的部分只做快速檢查（看檔案，不啟動 Python）就跳過，相依套件有改才重新安裝。
#
#   .\setup.ps1
#   .\setup.ps1 -Force     # 重新安裝 PyTorch 與相依套件並檢查顯示卡（環境壞掉時；ffmpeg 刪掉 tools 資料夾就會重裝）
#
# 需要：NVIDIA 顯示卡（CUDA 13 驅動）、Python 3.14（winget install Python.Python.3.14）。
param(
    [string]$PythonVersion = "3.14",
    [string]$Cuda = "cu130",
    [switch]$Force
)
$TorchVersion = "2.11.0"   # 和 constraints.txt 相同

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"   # 關掉進度條，Invoke-WebRequest 會快很多
$root = $PSScriptRoot
. (Join-Path $root "env.ps1")   # 模型、快取（含 pip 下載的安裝檔）放在 worker 資料夾裡

# fnm（Node.js 版本管理）每個 shell 都在 AppData\Local\fnm_multishells 建一個連結點並加進 PATH；
# pip 經過它時 Windows 會判定是「未受信任的掛接點」而失敗（WinError 448）。安裝時先從 PATH 拿掉（只影響這次執行）。
$env:PATH = ($env:PATH -split [IO.Path]::PathSeparator | Where-Object { $_ -and $_ -notmatch 'fnm_multishells' }) -join [IO.Path]::PathSeparator

# ---- ffmpeg（gyan.dev 的 essentials 版，含 NVENC）：tools\ffmpeg\bin ----------------
$ffmpegBin = Join-Path $root "tools\ffmpeg\bin"
if (Test-Path (Join-Path $ffmpegBin "ffmpeg.exe")) {
    Write-Host "ffmpeg 已存在，略過"
} else {
    Write-Host "安裝 ffmpeg"
    $dl = Join-Path $env:KARA_CACHE "tmp"   # 下載的暫存檔也不放 C 槽
    New-Item -ItemType Directory -Force $dl | Out-Null
    $zip = Join-Path $dl "ffmpeg-essentials.zip"
    Invoke-WebRequest "https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip" -OutFile $zip
    $tmp = Join-Path $dl "ffmpeg-essentials"
    Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
    Expand-Archive $zip $tmp
    $top = Get-ChildItem $tmp -Directory | Select-Object -First 1
    New-Item -ItemType Directory -Force (Join-Path $root "tools\ffmpeg") | Out-Null
    Copy-Item (Join-Path $top.FullName "bin") (Join-Path $root "tools\ffmpeg") -Recurse -Force
    Copy-Item (Join-Path $top.FullName "LICENSE") (Join-Path $root "tools\ffmpeg") -Force
    Remove-Item $tmp, $zip -Recurse -Force
}

# ---- Python 環境（.venv）：PyTorch CUDA 版 + kara-worker（editable，git pull 後直接生效）------
$venv = Join-Path $root ".venv"
$python = Join-Path $venv "Scripts\python.exe"
$site = Join-Path $venv "Lib\site-packages"
$stamp = Join-Path $venv ".kara-setup"   # 上次裝好時的相依套件指紋；和現在相同就不必重跑 pip
$pip = @("-m", "pip", "install", "--no-warn-script-location")
if (-not (Test-Path $python)) {
    Write-Host "建立 Python $PythonVersion 環境"
    py "-$PythonVersion" -m venv (Join-Path $root ".venv")
    & $python @pip --upgrade pip
    if ($LASTEXITCODE -ne 0) { throw "更新 pip 失敗" }
}

# 跑一段 Python，回傳 (成功與否, 輸出)。外部程式寫到 stderr 時，Windows PowerShell 5 在 Stop 模式會當成例外，所以暫時放寬
function Invoke-Py([string]$code) {
    $prev = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    $out = & $python -c $code 2>&1 | Out-String
    $ok = $LASTEXITCODE -eq 0
    $ErrorActionPreference = $prev
    return @($ok, $out.Trim())
}

# PyTorch 一定要是 CUDA 版（pip 的安裝紀錄是 torch-2.11.0+cu130.dist-info；被換成 PyPI 的 CPU 版時沒有 +cu130）。
# 只看資料夾，不 import torch（要好幾秒）；沒有就（重新）安裝
function Test-Dist([string]$name) { Test-Path (Join-Path $site "$name-$TorchVersion+$Cuda.dist-info\RECORD") }
$installed = $false
if ($Force -or -not (Test-Dist "torch") -or -not (Test-Dist "torchaudio")) {
    Write-Host "安裝 PyTorch（CUDA 版：$Cuda）"
    & $python @pip --force-reinstall "torch==$TorchVersion" "torchaudio==$TorchVersion" --index-url "https://download.pytorch.org/whl/$Cuda"
    if ($LASTEXITCODE -ne 0) { throw "安裝 PyTorch 失敗" }
    $installed = $true
} else {
    Write-Host "PyTorch $TorchVersion（$Cuda）已安裝，略過"
}

# kara-worker 與相依套件：pyproject.toml、constraints.txt、Python / CUDA 版本都沒變就不必重跑 pip
$want = (@("python=$PythonVersion", "cuda=$Cuda", "torch=$TorchVersion") +
    (@("pyproject.toml", "constraints.txt") | ForEach-Object { (Get-FileHash (Join-Path $root $_) -Algorithm SHA256).Hash })) -join "`n"
$have = if (Test-Path $stamp) { (Get-Content $stamp -Raw).Trim() } else { "" }
if ($Force -or $installed -or $have -ne $want -or -not (Test-Path (Join-Path $venv "Scripts\kara-worker.exe"))) {
    Write-Host "安裝 kara-worker 與相依套件"
    Remove-Item $stamp -ErrorAction SilentlyContinue   # 裝到一半中斷時，下次一定重裝
    & $python @pip -e $root -c (Join-Path $root "constraints.txt")
    if ($LASTEXITCODE -ne 0) { throw "安裝失敗" }
    $installed = $true
} else {
    Write-Host "kara-worker 與相依套件沒有變動，略過"
}

if (-not $installed) {
    Write-Host ""
    Write-Host "環境已是最新。啟動：.\worker.ps1（環境壞掉時執行 .\setup.ps1 -Force）"
    exit 0
}

# 有安裝東西時才做最後確認（要載入 PyTorch，比較久）：PyTorch 是 CUDA 版、torchaudio 載入得了、看得到顯示卡
$check = Invoke-Py @"
import torch, torchaudio
assert torch.version.cuda, 'PyTorch 不是 CUDA 版'
gpu = torch.cuda.get_device_name(0) if torch.cuda.is_available() else '偵測不到顯示卡（請確認 NVIDIA 驅動支援 CUDA 13）'
print(f'PyTorch {torch.__version__}、torchaudio {torchaudio.__version__}：{gpu}')
"@
if (-not $check[0]) { throw "PyTorch 或 torchaudio 載入失敗：$($check[1])" }
Write-Host $check[1]
Set-Content $stamp $want -Encoding UTF8   # 全部成功才記下來

Write-Host ""
Write-Host "完成。啟動：.\worker.ps1 --nas http://NAS的位址:8765 --name 這台的名稱 [--token 密碼]"
