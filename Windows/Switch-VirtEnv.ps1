#Requires -Version 5.1
<#
.SYNOPSIS
    Windows 11 Hypervisor(WSL2/Docker Desktop) <-> VMware Guest CPU 가상화(Nested VT-x) 전환 및 테스트 스크립트
.DESCRIPTION
    - 이 파일은 반드시 'UTF-8 with BOM'으로 저장하세요 (Windows PowerShell 5.1 한글 깨짐 방지).
    - VMware는 Hypervisor ON 상태에서도 WHP 모드로 동작하지만 Nested VT-x(vhv)는 지원하지 않습니다.
      Nested VT-x가 필요할 때만 Hypervisor를 꺼야 하며, 이때 Hyper-V / VirtualMachinePlatform 기능 자체를
      끌 필요는 없습니다 (BCD hypervisorlaunchtype off + VBS 해제로 충분).
    - .vmx 파일은 읽기 전용으로 점검만 하며, 스크립트가 수정하지 않습니다.
    - [부팅 메뉴 모드] SetupBootMenu 로 부팅 항목을 둘로 나누면, 모드 전환은 항목별 BCD 값
      (hypervisorlaunchtype / vsmlaunchtype)으로만 수행합니다. 전역 VBS 레지스트리는 기본적으로
      건드리지 않으며, VMware 항목에서 Hypervisor가 해제되지 않을 때만 -DisableVbsRegistry(전역)를 사용합니다.
      HVCI/WindowsHello 레지스트리와 GPO 는 항목별로 나눌 수 없습니다.
.EXAMPLE
    .\Switch-VirtEnv.ps1
    .\Switch-VirtEnv.ps1 -Action Status
    .\Switch-VirtEnv.ps1 -Action ToWslDocker -RestoreVbs
    .\Switch-VirtEnv.ps1 -Action ToVMware -DisableVbsRegistry
    .\Switch-VirtEnv.ps1 -Action TestWslDocker
    .\Switch-VirtEnv.ps1 -Action TestVMware -VmxPath "D:\VMs\Kali\Kali.vmx"
    .\Switch-VirtEnv.ps1 -Action SetupBootMenu
    .\Switch-VirtEnv.ps1 -Action RemoveBootMenu
#>

[CmdletBinding(SupportsShouldProcess = $true)]
param(
    [ValidateSet("Menu", "Status", "ToWslDocker", "ToVMware", "TestWslDocker", "TestVMware", "SetupBootMenu", "RemoveBootMenu")]
    [string]$Action = "Menu",

    [string]$VmxPath = "",

    # ToVMware 시 VBS/HVCI/WindowsHello 레지스트리를 백업 후 비활성화
    [switch]$DisableVbsRegistry,

    # ToWslDocker 시 백업된 VBS 레지스트리 설정을 복원
    [switch]$RestoreVbs,

    # 재부팅/확인 프롬프트 억제 (복원 여부와는 무관: 복원은 -RestoreVbs 로만 수행)
    [switch]$NoRebootPrompt,

    [switch]$RecoveryKeyReady
)

$ErrorActionPreference = "Stop"
$BackupDir     = Join-Path $env:ProgramData "VirtEnvSwitch"
$BackupFile    = Join-Path $BackupDir "vbs_backup.json"
$BootEntryFile = Join-Path $BackupDir "bootentries.json"
$script:RestartNeeded = $false

# DeviceGuard 관련 레지스트리 경로
$DgPath      = "HKLM:\SYSTEM\CurrentControlSet\Control\DeviceGuard"
$HvciPath    = "$DgPath\Scenarios\HypervisorEnforcedCodeIntegrity"
$HelloPath   = "$DgPath\Scenarios\WindowsHello"
$LsaPath     = "HKLM:\SYSTEM\CurrentControlSet\Control\Lsa"
$PolicyPath  = "HKLM:\SOFTWARE\Policies\Microsoft\Windows\DeviceGuard"

# 백업/복원 대상 (경로, 값 이름)
$VbsRegItems = @(
    @{ Path = $DgPath;    Name = "EnableVirtualizationBasedSecurity" },
    @{ Path = $HvciPath;  Name = "Enabled" },
    @{ Path = $HelloPath; Name = "Enabled" }
)

# ==============================================================================
# 유틸리티 함수
# ==============================================================================
function Write-Section {
    param([string]$Title)
    Write-Host ""
    Write-Host "============================================================" -ForegroundColor Cyan
    Write-Host "  $Title" -ForegroundColor Cyan
    Write-Host "============================================================" -ForegroundColor Cyan
}

function Write-CheckResult {
    param(
        [string]$Item,
        [ValidateSet("PASS", "WARN", "FAIL", "INFO")]
        [string]$Level,
        [string]$Detail
    )
    $color = switch ($Level) {
        "PASS" { "Green" }
        "WARN" { "Yellow" }
        "FAIL" { "Red" }
        "INFO" { "Gray" }
    }
    Write-Host ("[{0,-4}] " -f $Level) -ForegroundColor $color -NoNewline
    Write-Host ("{0,-30} : {1}" -f $Item, $Detail)
}

# 네이티브 명령 실행 래퍼
# - $ErrorActionPreference="Stop" + 2>&1 조합(PS 5.1 NativeCommandError) 문제를 방지
# - UTF-16 출력에 섞인 널 문자 제거
function Invoke-Native {
    param(
        [Parameter(Mandatory)][string]$File,
        [string[]]$Arguments = @()
    )
    $prev = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    $code = -1
    $out = @()
    try {
        $out = & $File @Arguments 2>&1 | ForEach-Object { "$_" }
        $code = $LASTEXITCODE
    } catch {
        $out = @("$($_.Exception.Message)")
        $code = -1
    } finally {
        $ErrorActionPreference = $prev
    }
    $text = (($out -join "`n") -replace "`0", "").Trim()
    [PSCustomObject]@{
        ExitCode = $code
        Output   = $text
        Lines    = @($text -split "`r?`n" | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne "" })
    }
}

function Get-RegDword {
    param([string]$Path, [string]$Name)
    if (Test-Path $Path) {
        $prop = Get-ItemProperty -Path $Path -Name $Name -ErrorAction SilentlyContinue
        if ($null -ne $prop) { return $prop.$Name }
    }
    return $null
}

function Set-RegDword {
    param([string]$Path, [string]$Name, [int]$Value)
    if (-not (Test-Path $Path)) {
        New-Item -Path $Path -Force | Out-Null
    }
    Set-ItemProperty -Path $Path -Name $Name -Value $Value -Type DWord -Force
}

function Get-BcdValue {
    param([string]$Key, [string]$Id = "{current}")
    $r = Invoke-Native bcdedit @("/enum", $Id)
    if ($r.ExitCode -ne 0) { return "Unavailable" }
    if ($r.Output -match "(?im)^\s*$([regex]::Escape($Key))\s+(\S+)") {
        return $Matches[1].Trim()
    }
    return "Not Set (Default)"
}

function Set-BcdValue {
    param([string]$Id, [string]$Name, [string]$Value)
    $r = Invoke-Native bcdedit @("/set", $Id, $Name, $Value)
    return ($r.ExitCode -eq 0)
}

# 지정한 BCD 항목의 실제 GUID (/v 로 {current} 별칭을 GUID 로 해석)
function Get-BcdIdentifier {
    param([string]$Id = "{current}")
    $r = Invoke-Native bcdedit @("/enum", $Id, "/v")
    if ($r.Output -match "(?im)^\s*\S+\s+(\{[0-9a-fA-F-]{36}\})\s*$") { return $Matches[1].ToLower() }
    return $null
}

function Get-BootMenuConfig {
    if (-not (Test-Path $BootEntryFile)) { return $null }
    try {
        $cfg = Get-Content $BootEntryFile -Raw | ConvertFrom-Json
        $guidPattern = '^\{[0-9a-fA-F-]{36}\}$'
        if ($cfg.VmwareGuid -notmatch $guidPattern -or $cfg.WslGuid -notmatch $guidPattern -or
            $cfg.VmwareGuid -eq $cfg.WslGuid) { return $null }
        return $cfg
    } catch { return $null }
}

function Save-BootMenuConfig {
    param($Cfg)
    if (-not (Test-Path $BackupDir)) { New-Item -Path $BackupDir -ItemType Directory -Force | Out-Null }
    $Cfg | ConvertTo-Json | Set-Content -Path $BootEntryFile -Encoding UTF8
}

# 설정 파일의 두 GUID 가 실제 BCD 에 모두 존재할 때만 "사용 중"으로 판정
function Test-BootMenuInUse {
    $cfg = Get-BootMenuConfig
    if ($null -eq $cfg) { return $false }
    $all = (Invoke-Native bcdedit @("/v", "/enum", "osloader")).Output.ToLower()
    return ($all.Contains($cfg.VmwareGuid.ToLower()) -and $all.Contains($cfg.WslGuid.ToLower()))
}

# 현재 부팅된 항목의 역할: Wsl / Vmware / Unknown / None(부팅 메뉴 미구성)
function Get-CurrentBootRole {
    $cfg = Get-BootMenuConfig
    if ($null -eq $cfg) { return "None" }
    $cur = Get-BcdIdentifier "{current}"
    if ($cur -eq $cfg.VmwareGuid.ToLower()) { return "Vmware" }
    if ($cur -eq $cfg.WslGuid.ToLower())    { return "Wsl" }
    return "Unknown"
}

# 전환 대상 BCD 항목: 부팅 메뉴 모드면 역할별 GUID, 아니면 {current}
# (어느 항목으로 부팅했든 반대편 항목의 값을 건드리지 않음)
function Get-BcdTarget {
    param([ValidateSet("Wsl", "Vmware")][string]$Role)
    if (Test-BootMenuInUse) {
        $cfg = Get-BootMenuConfig
        if ($Role -eq "Vmware") { return $cfg.VmwareGuid } else { return $cfg.WslGuid }
    }
    return "{current}"
}

function Request-RebootIfNeeded {
    if ($NoRebootPrompt) {
        Write-Host "`n[안내] 변경 사항을 적용하려면 시스템을 재부팅해야 합니다." -ForegroundColor Yellow
        return
    }
    if ($script:RestartNeeded) {
        Write-Host "`n[안내] Windows 기능 변경으로 재부팅이 필요합니다." -ForegroundColor Yellow
    }
    $ans = Read-Host "`n변경 사항 적용을 위해 지금 재부팅하시겠습니까? (Y/N)"
    if ($ans -match "^[Yy]$") {
        Write-Host "5초 후 재부팅합니다..." -ForegroundColor Yellow
        shutdown /r /t 5
    } else {
        Write-Host "재부팅 후 전환된 환경이 적용됩니다." -ForegroundColor Yellow
    }
}

# ==============================================================================
# VBS 레지스트리 백업 / 복원 / 비활성화
# ==============================================================================
function Get-VbsRegSnapshot {
    foreach ($it in $VbsRegItems) {
        $v = Get-RegDword -Path $it.Path -Name $it.Name
        [PSCustomObject]@{
            Path   = $it.Path
            Name   = $it.Name
            Exists = ($null -ne $v)
            Value  = $v
        }
    }
}

function Save-VbsBackup {
    if (-not (Test-Path $BackupDir)) { New-Item -Path $BackupDir -ItemType Directory -Force | Out-Null }
    $snap = @(Get-VbsRegSnapshot)

    if (Test-Path $BackupFile) {
        # 현재 값이 모두 0(이미 비활성화)이면 기존 백업이 원본이므로 유지
        $allZero = (@($snap | Where-Object { $_.Exists -and $_.Value -eq 0 }).Count -eq $snap.Count)
        if ($allZero) { return }
        # 그렇지 않으면 이전 백업은 낡은 것이므로 보관 후 새로 저장
        $stamp = Get-Date -Format "yyyyMMdd-HHmmss"
        Move-Item -Path $BackupFile -Destination (Join-Path $BackupDir "vbs_backup_old_$stamp.json") -Force
    }

    [PSCustomObject]@{
        SavedAt = (Get-Date).ToString("o")
        Items   = $snap
    } | ConvertTo-Json -Depth 4 | Set-Content -Path $BackupFile -Encoding UTF8
}

function Restore-VbsBackup {
    $bak = Get-Content $BackupFile -Raw | ConvertFrom-Json
    foreach ($it in @($bak.Items)) {
        if ($it.Exists) {
            Set-RegDword $it.Path $it.Name ([int]$it.Value)
        } else {
            # 원래 값이 없었던 항목은 삭제하여 원상복구
            if (Test-Path $it.Path) {
                Remove-ItemProperty -Path $it.Path -Name $it.Name -ErrorAction SilentlyContinue
            }
        }
    }
    # 복원 후 백업을 보관 파일로 이동 (다음 비활성화 때 낡은 값이 복원되는 것 방지)
    $stamp = Get-Date -Format "yyyyMMdd-HHmmss"
    Move-Item -Path $BackupFile -Destination (Join-Path $BackupDir "vbs_backup_restored_$stamp.json") -Force
}

# ==============================================================================
# 1. 현재 상태 수집 및 출력
# ==============================================================================
function Get-VirtEnvironmentState {
    $cs  = Get-CimInstance -ClassName Win32_ComputerSystem
    $cpu = Get-CimInstance -ClassName Win32_Processor | Select-Object -First 1
    $dg  = Get-CimInstance -ClassName Win32_DeviceGuard -Namespace "root\Microsoft\Windows\DeviceGuard" -ErrorAction SilentlyContinue

    $vbsStatusCode = if ($null -ne $dg) { [int]$dg.VirtualizationBasedSecurityStatus } else { -1 }
    $vbsStatusText = switch ($vbsStatusCode) {
        0 { "Disabled (0)" }
        1 { "Enabled but Not Running (1)" }
        2 { "Running (2)" }
        default { "Unknown" }
    }

    $secServices = @()
    if ($null -ne $dg -and $dg.SecurityServicesRunning) {
        foreach ($svc in $dg.SecurityServicesRunning) {
            switch ($svc) {
                1 { $secServices += "CredentialGuard" }
                2 { $secServices += "HVCI(MemoryIntegrity)" }
                3 { $secServices += "SecureLaunch" }
                4 { $secServices += "SMM" }
                5 { $secServices += "KernelShadowStacks" }
            }
        }
    }

    [PSCustomObject]@{
        HypervisorPresent  = [bool]$cs.HypervisorPresent
        BcdHypervisorType  = Get-BcdValue -Key "hypervisorlaunchtype"
        BcdVsmType         = Get-BcdValue -Key "vsmlaunchtype"
        VbsStatusCode      = $vbsStatusCode
        VbsStatusText      = $vbsStatusText
        VbsRunningServices = if ($secServices.Count -gt 0) { $secServices -join ", " } else { "None" }
        RegVbsEnabled      = Get-RegDword -Path $DgPath    -Name "EnableVirtualizationBasedSecurity"
        RegHvciEnabled     = Get-RegDword -Path $HvciPath  -Name "Enabled"
        RegWinHelloEnabled = Get-RegDword -Path $HelloPath -Name "Enabled"
        PolicyVbsEnabled   = Get-RegDword -Path $PolicyPath -Name "EnableVirtualizationBasedSecurity"
        PolicyLsaCfgFlags  = Get-RegDword -Path $PolicyPath -Name "LsaCfgFlags"
        LsaCfgFlags        = Get-RegDword -Path $LsaPath    -Name "LsaCfgFlags"
        BiosVirtEnabled    = [bool]$cpu.VirtualizationFirmwareEnabled
    }
}

function Show-Status {
    Write-Section "현재 가상화 및 하이퍼바이저 상태 진단"
    $st = Get-VirtEnvironmentState
    $nz = { param($v) if ($null -eq $v) { "Not Set" } else { "$v" } }

    if ($st.HypervisorPresent) {
        Write-Host "▶ 현재 활성 모드 : " -NoNewline
        Write-Host "Hypervisor ON (WSL2 / Docker Desktop 가능, VMware Nested VT-x 제한)" -ForegroundColor Green
    } else {
        Write-Host "▶ 현재 활성 모드 : " -NoNewline
        Write-Host "Hypervisor OFF (VMware Guest CPU 가상화 가능, WSL2 / Docker Desktop 불가)" -ForegroundColor Magenta
    }

    # 재부팅 대기 여부 (명시적 auto/off 설정만 비교; Not Set 은 기본 동작이라 판단 불가)
    $pendingReboot = $false
    if ($st.HypervisorPresent -and ($st.BcdHypervisorType -ieq "Off")) { $pendingReboot = $true }
    if ((-not $st.HypervisorPresent) -and ($st.BcdHypervisorType -ieq "Auto")) { $pendingReboot = $true }
    if ($pendingReboot) {
        Write-Host "  ※ 주의: BCD 설정과 현재 실행 상태가 다릅니다. 재부팅이 필요합니다." -ForegroundColor Yellow
    }

    Write-Host ""
    Write-CheckResult "런타임 Hypervisor 활성"        "INFO" "$($st.HypervisorPresent)"
    Write-CheckResult "BCD hypervisorlaunchtype"       "INFO" $st.BcdHypervisorType
    Write-CheckResult "BCD vsmlaunchtype"              "INFO" $st.BcdVsmType
    Write-CheckResult "VBS 실행 상태"                  $(if ($st.VbsStatusCode -eq 0) { "PASS" } else { "WARN" }) $st.VbsStatusText
    Write-CheckResult "VBS 활성 보안 서비스"           "INFO" $st.VbsRunningServices
    Write-CheckResult "레지스트리 VBS"                 "INFO" (& $nz $st.RegVbsEnabled)
    Write-CheckResult "레지스트리 HVCI(메모리 무결성)" "INFO" (& $nz $st.RegHvciEnabled)
    Write-CheckResult "레지스트리 WindowsHello VBS"    "INFO" (& $nz $st.RegWinHelloEnabled)
    Write-CheckResult "GPO VBS 정책"                   $(if ($st.PolicyVbsEnabled -eq 1) { "WARN" } else { "INFO" }) (& $nz $st.PolicyVbsEnabled)
    Write-CheckResult "LSA CredentialGuard(LsaCfgFlags)" $(if ($st.LsaCfgFlags -gt 0) { "WARN" } else { "INFO" }) ("{0} (1=UEFI Lock, 2=Lock 없음)" -f (& $nz $st.LsaCfgFlags))

    $biosMsg = if ($st.HypervisorPresent) {
        "$($st.BiosVirtEnabled) (Hypervisor 활성 상태에서는 False로 표기될 수 있음)"
    } else {
        "$($st.BiosVirtEnabled)"
    }
    Write-CheckResult "BIOS CPU 가상화(VT-x/AMD-V)" $(if ($st.BiosVirtEnabled -or $st.HypervisorPresent) { "PASS" } else { "FAIL" }) $biosMsg

    $vmp = Get-WindowsOptionalFeature -Online -FeatureName VirtualMachinePlatform -ErrorAction SilentlyContinue
    $wsl = Get-WindowsOptionalFeature -Online -FeatureName Microsoft-Windows-Subsystem-Linux -ErrorAction SilentlyContinue
    Write-CheckResult "VirtualMachinePlatform 기능" $(if ($vmp.State -eq "Enabled") { "PASS" } else { "WARN" }) "$($vmp.State)"
    Write-CheckResult "WSL 선택적 기능"             $(if ($wsl.State -eq "Enabled") { "PASS" } else { "WARN" }) "$($wsl.State)"

    if (Test-BootMenuInUse) {
        $cfg  = Get-BootMenuConfig
        $role = Get-CurrentBootRole
        $roleText = if ($role -eq "Wsl") { "WSL2/Docker 항목 (Hypervisor ON)" }
                    elseif ($role -eq "Vmware") { "VMware Native 항목 (Hypervisor OFF)" }
                    else { "알 수 없음" }
        $verText = if ($null -eq $cfg.VmwareEntryVerified) { "미검증 (VMware 항목으로 부팅 후 TestVMware 실행)" }
                   elseif ($cfg.VmwareEntryVerified) { "성공 - 항목별 BCD 설정만으로 Hypervisor 해제 확인 ($($cfg.VerifiedAt))" }
                   else { "실패 - 전역 설정(-DisableVbsRegistry) 필요 ($($cfg.VerifiedAt))" }
        Write-CheckResult "부팅 선택 메뉴"    "INFO" "구성됨"
        Write-CheckResult "현재 부팅 항목"    "INFO" $roleText
        Write-CheckResult "VMware 항목 검증"  $(if ($cfg.VmwareEntryVerified -eq $false) { "WARN" } else { "INFO" }) $verText
    }
}

# ==============================================================================
# 2. Hypervisor ON 전환 (WSL2 + Docker Desktop 모드)
# ==============================================================================
function Enable-WslDockerMode {
    Write-Section "Hypervisor ON 전환 (WSL2 + Docker Desktop 모드)"
    $menu   = Test-BootMenuInUse
    $target = Get-BcdTarget -Role Wsl
    if ($menu) {
        Write-Host "  [부팅 메뉴 모드] 대상 항목: WSL2/Docker 항목 $target (VMware 항목은 변경하지 않음)" -ForegroundColor Gray
    }

    Write-Host "[1/3] BCD 부팅 설정 활성화 중..." -ForegroundColor White
    if (Set-BcdValue -Id $target -Name "hypervisorlaunchtype" -Value "auto") {
        Write-CheckResult "BCD hypervisorlaunchtype" "PASS" "auto 설정 완료"
    } else {
        Write-CheckResult "BCD hypervisorlaunchtype" "FAIL" "bcdedit 설정 실패"
        return
    }
    Invoke-Native bcdedit @("/deletevalue", $target, "vsmlaunchtype") | Out-Null

    Write-Host "[2/3] WSL2 필수 Windows 기능 확인 중..." -ForegroundColor White
    $features = @("Microsoft-Windows-Subsystem-Linux", "VirtualMachinePlatform")
    foreach ($f in $features) {
        $state = (Get-WindowsOptionalFeature -Online -FeatureName $f -ErrorAction SilentlyContinue).State
        if ($state -ne "Enabled") {
            Write-Host "  - $f 기능 활성화 중..." -ForegroundColor Yellow
            $res = Enable-WindowsOptionalFeature -Online -FeatureName $f -All -NoRestart
            if ($res.RestartNeeded) { $script:RestartNeeded = $true }
            Write-CheckResult $f "PASS" "Enabled (재부팅 후 적용)"
        } else {
            Write-CheckResult $f "PASS" "이미 활성화됨"
        }
    }

    Write-Host "[3/3] VBS 레지스트리 백업 확인 중..." -ForegroundColor White
    if (Test-Path $BackupFile) {
        $doRestore = $RestoreVbs.IsPresent
        if ($doRestore) {
            Restore-VbsBackup
            Write-CheckResult "VBS 레지스트리 복원" "PASS" "백업값 복원 완료 (원래 없던 값은 삭제)"
        } else {
            Write-CheckResult "VBS 레지스트리 복원" "INFO" "건너뜀 (WSL2/Docker 실행에는 VBS 불필요, 복원하려면 -RestoreVbs)"
        }
    } else {
        Write-CheckResult "VBS 백업 파일" "INFO" "없음 (기본 상태 유지)"
    }

    Request-RebootIfNeeded
}

# ==============================================================================
# 3. Hypervisor OFF 전환 (VMware Guest CPU 가상화 모드)
# ==============================================================================
function Enable-VMwareMode {
    Write-Section "Hypervisor OFF 전환 (VMware Guest CPU 가상화 모드)"
    $menu   = Test-BootMenuInUse
    $target = Get-BcdTarget -Role Vmware
    if ($menu) {
        Write-Host "  [부팅 메뉴 모드] 대상 항목: VMware 항목 $target (WSL2/Docker 항목은 변경하지 않음)" -ForegroundColor Gray
    }

    Write-Host "BCD 하이퍼바이저 비활성화 설정 중..." -ForegroundColor White
    $ok1 = Set-BcdValue -Id $target -Name "hypervisorlaunchtype" -Value "off"
    if (-not $ok1) { throw "hypervisorlaunchtype 설정에 실패했습니다." }
    $ok2 = Set-BcdValue -Id $target -Name "vsmlaunchtype"        -Value "off"
    Write-CheckResult "BCD hypervisorlaunchtype" $(if ($ok1) { "PASS" } else { "FAIL" }) $(if ($ok1) { "off 설정 완료" } else { "설정 실패" })
    Write-CheckResult "BCD vsmlaunchtype"        $(if ($ok2) { "PASS" } else { "FAIL" }) $(if ($ok2) { "off 설정 완료" } else { "설정 실패" })

    if (-not $ok2) { throw "vsmlaunchtype 설정에 실패했습니다." }

    Write-Host "VBS / HVCI / WindowsHello DeviceGuard 점검..." -ForegroundColor White
    $st = Get-VirtEnvironmentState

    if ($menu -and -not $DisableVbsRegistry.IsPresent) {
        # 부팅 메뉴 모드 기본 동작: 전역 레지스트리는 건드리지 않고 항목별 BCD 설정만 적용
        Write-CheckResult "VBS 레지스트리" "INFO" "변경 안 함 (항목별 BCD 설정만 적용 - 두 항목 분리 유지)"
        Write-Host "  VMware 항목으로 부팅한 뒤 -Action TestVMware 로 Hypervisor 해제 여부를 확인하세요." -ForegroundColor Yellow
        Write-Host "  해제되지 않으면 -Action ToVMware -DisableVbsRegistry 로 전역 설정을 변경해야 하며," -ForegroundColor Yellow
        Write-Host "  이 경우 WSL2/Docker 항목에서도 VBS가 꺼진 상태가 됩니다 (복원: -Action ToWslDocker -RestoreVbs)." -ForegroundColor Yellow
    } else {
        $needVbsDisable = ($st.VbsStatusCode -gt 0) -or ($st.RegVbsEnabled -eq 1) -or ($st.RegHvciEnabled -eq 1) -or ($st.RegWinHelloEnabled -eq 1)

        if ($needVbsDisable) {
            Write-Host "  ※ Windows 11에서 VBS/HVCI/WindowsHello 시나리오가 켜져 있으면" -ForegroundColor Yellow
            Write-Host "    bcdedit를 off로 설정해도 재부팅 시 하이퍼바이저가 강제 활성화될 수 있습니다." -ForegroundColor Yellow
            if ($menu) {
                Write-Host "    (전역 설정: WSL2/Docker 항목에도 적용됩니다.)" -ForegroundColor Yellow
            }

            $doVbs = $DisableVbsRegistry.IsPresent
            if ($doVbs) {
                Save-VbsBackup
                Set-RegDword $DgPath    "EnableVirtualizationBasedSecurity" 0
                Set-RegDword $HvciPath  "Enabled" 0
                Set-RegDword $HelloPath "Enabled" 0
                Write-CheckResult "VBS/HVCI/WinHello 비활성화" "PASS" "레지스트리 적용 및 백업 완료 ($BackupFile)"
            } else {
                Write-CheckResult "VBS 레지스트리 변경" "WARN" "건너뜀 (재부팅 후에도 Hypervisor가 켜져 있다면 -DisableVbsRegistry 로 재실행)"
            }
        } else {
            Write-CheckResult "VBS / DeviceGuard" "PASS" "이미 비활성화 상태"
        }
    }

    # 스크립트가 직접 바꿀 수 없는 요인(GPO, Credential Guard, UEFI Lock) 경고
    if ($st.PolicyVbsEnabled -eq 1) {
        Write-CheckResult "GPO VBS 정책" "WARN" "그룹 정책이 VBS를 켜고 있어 재부팅 후 다시 활성화될 수 있습니다 (gpedit: 장치 보호 > 가상화 기반 보안 설정)"
    }
    if (($st.LsaCfgFlags -gt 0) -or ($st.PolicyLsaCfgFlags -gt 0)) {
        Write-CheckResult "Credential Guard" "WARN" "활성 설정이 있습니다. LsaCfgFlags=1(UEFI Lock)이면 레지스트리 변경만으로 해제되지 않으며 UEFI 변수 해제 절차가 필요합니다."
    }

    Request-RebootIfNeeded
}

# ==============================================================================
# 4. WSL2 / Docker Desktop 환경 테스트
# ==============================================================================
function Test-WslDockerMode {
    Write-Section "WSL2 + Docker Desktop 환경 동작 테스트"
    $st = Get-VirtEnvironmentState
    $allPass = $true

    # 1) Hypervisor 런타임 확인
    if ($st.HypervisorPresent) {
        Write-CheckResult "Hypervisor 런타임" "PASS" "활성화됨 (WSL2 실행 가능)"
    } else {
        Write-CheckResult "Hypervisor 런타임" "FAIL" "비활성화 상태입니다. 먼저 'ToWslDocker' 전환 후 재부팅하세요."
        $allPass = $false
    }

    $wsl = Get-Command wsl.exe -ErrorAction SilentlyContinue
    if ($wsl) {
        $distros = Invoke-Native $wsl.Source @('-l', '-v')
        if ($distros.ExitCode -eq 0 -and $distros.Output -match '(?im)^\s*\*?\s*docker-desktop\s+.+\s+2\s*$') {
            Write-CheckResult "Docker Desktop WSL2 배포판" "PASS" "docker-desktop (버전 2)"
        } else {
            Write-CheckResult "Docker Desktop WSL2 배포판" "FAIL" "docker-desktop 버전 2를 확인하지 못했습니다. Docker Desktop의 WSL 2 엔진을 확인하세요."
            $allPass = $false
        }
    } else {
        Write-CheckResult "WSL" "FAIL" "wsl.exe를 찾을 수 없습니다."
        $allPass = $false
    }

    $docker = Get-Command docker.exe -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty Source
    if (-not $docker) {
        $docker = @(
            (Join-Path $env:LOCALAPPDATA 'Programs\DockerDesktop\resources\bin\docker.exe'),
            (Join-Path $env:ProgramFiles 'Docker\Docker\resources\bin\docker.exe')
        ) | Where-Object { Test-Path -LiteralPath $_ -PathType Leaf } | Select-Object -First 1
    }
    if ($docker) {
        $engine = Invoke-Native $docker @('info', '--format', '{{.OSType}}')
        if ($engine.ExitCode -eq 0 -and $engine.Output -eq 'linux') {
            Write-CheckResult "Docker Engine" "PASS" "Linux 컨테이너 엔진 응답"
        } else {
            Write-CheckResult "Docker Engine" "FAIL" "Docker Desktop을 실행하고 Linux 컨테이너 엔진을 확인하세요."
            $allPass = $false
        }
    } else {
        Write-CheckResult "Docker CLI" "FAIL" "docker.exe를 찾을 수 없습니다."
        $allPass = $false
    }

    Write-Host ""
    if ($allPass) {
        Write-Host "▶ 최종 결과: WSL2 / Docker Desktop 실습 준비 완료!" -ForegroundColor Green
    } else {
        Write-Host "▶ 최종 결과: 일부 항목 점검 필요 (위 FAIL/WARN 항목 확인)" -ForegroundColor Yellow
    }
}

# ==============================================================================
# 5. VMware Guest CPU 가상화(Nested VT-x) 환경 테스트 (읽기 전용 점검)
# ==============================================================================
function Show-HypervisorCause {
    Write-Host "  [원인 진단 참고] DeviceGuard / Kernel-Boot 로그 조회 중..." -ForegroundColor Yellow

    $dgEvts = Get-WinEvent -FilterHashtable @{ LogName = "Microsoft-Windows-DeviceGuard/Operational" } -MaxEvents 3 -ErrorAction SilentlyContinue
    foreach ($e in @($dgEvts)) {
        $msg = ($e.Message -split "`r?`n")[0]
        Write-Host "   - [DeviceGuard][$($e.TimeCreated)] (ID $($e.Id)) $msg" -ForegroundColor DarkYellow
    }

    $bootEvts = Get-WinEvent -FilterHashtable @{
        LogName = "System"; ProviderName = "Microsoft-Windows-Kernel-Boot"; Id = 153
    } -MaxEvents 2 -ErrorAction SilentlyContinue
    foreach ($e in @($bootEvts)) {
        $msg = ($e.Message -split "`r?`n")[0]
        Write-Host "   - [Kernel-Boot 153][$($e.TimeCreated)] $msg" -ForegroundColor DarkYellow
    }

    Write-Host "  ※ 정확한 원인은 msinfo32의 '가상화 기반 보안 서비스 구성/실행 중' 항목으로 확인하세요." -ForegroundColor Yellow
    Write-Host "  ※ 해결 팁: 코어 격리(메모리 무결성) 해제, '-DisableVbsRegistry' 실행, GPO/Credential Guard/UEFI Lock 해제 확인" -ForegroundColor Yellow
}

function Test-VMwareMode {
    param([string]$TargetVmx = $VmxPath)
    Write-Section "VMware Guest CPU 가상화(Nested VT-x) 환경 테스트"
    $st = Get-VirtEnvironmentState
    $allPass = $true

    # 1) Hypervisor OFF 여부 (핵심)
    if (-not $st.HypervisorPresent) {
        Write-CheckResult "Windows Hypervisor 해제" "PASS" "완전히 꺼짐 (VMware 네이티브 모드 가능)"
    } else {
        Write-CheckResult "Windows Hypervisor 해제" "FAIL" "Hypervisor가 아직 실행 중입니다!"
        $allPass = $false
        Show-HypervisorCause
    }

    # 2) VBS 비활성 확인
    if ($st.VbsStatusCode -eq 0) {
        Write-CheckResult "VBS(가상화 기반 보안) 상태" "PASS" "Disabled (0)"
    } else {
        Write-CheckResult "VBS(가상화 기반 보안) 상태" "FAIL" "$($st.VbsStatusText) / 활성 서비스: $($st.VbsRunningServices)"
        $allPass = $false
    }

    # 2-1) 스크립트가 바꾸지 못하는 요인 점검
    if ($st.PolicyVbsEnabled -eq 1) {
        Write-CheckResult "GPO VBS 정책" "WARN" "그룹 정책으로 VBS가 강제될 수 있습니다."
    }
    if (($st.LsaCfgFlags -gt 0) -or ($st.PolicyLsaCfgFlags -gt 0)) {
        Write-CheckResult "Credential Guard" "WARN" "LsaCfgFlags=$($st.LsaCfgFlags) (1이면 UEFI Lock)"
    }

    # 3) BIOS 하드웨어 가상화 확인
    if (-not $st.HypervisorPresent) {
        if ($st.BiosVirtEnabled) {
            Write-CheckResult "BIOS VT-x / AMD-V" "PASS" "활성화됨"
        } else {
            Write-CheckResult "BIOS VT-x / AMD-V" "FAIL" "BIOS/UEFI에서 Intel VT-x 또는 AMD-V를 활성화해야 합니다."
            $allPass = $false
        }
    }

    # 4) VMware 설치 및 핵심 서비스 확인
    $vmrunPath = Get-Command vmrun.exe -ErrorAction SilentlyContinue | Select-Object -First 1 -ExpandProperty Source
    if (-not $vmrunPath) {
        $vmrunPath = @(${env:ProgramFiles(x86)}, $env:ProgramFiles) | Where-Object { $_ } |
            ForEach-Object { Join-Path $_ 'VMware\VMware Workstation\vmrun.exe' } |
            Where-Object { Test-Path -LiteralPath $_ -PathType Leaf } | Select-Object -First 1
    }

    if ($vmrunPath) {
        Write-CheckResult "VMware Workstation 설치" "PASS" (Split-Path -Parent $vmrunPath)
        foreach ($svcName in @("VMAuthdService", "VMnetDHCP", "VMware NAT Service")) {
            $svc = Get-Service -Name $svcName -ErrorAction SilentlyContinue
            if ($svc -and $svc.Status -eq "Running") {
                Write-CheckResult "서비스 ($svcName)" "PASS" "Running"
            } else {
                Write-CheckResult "서비스 ($svcName)" "WARN" "$(if ($svc) { $svc.Status } else { '미설치' })"
            }
        }
    } else {
        Write-CheckResult "VMware Workstation 설치" "WARN" "기본 경로에서 vmrun.exe를 찾지 못했습니다."
    }

    # 5) .vmx 의 Nested Virtualization 설정(vhv.enable) 읽기 전용 점검 (파일은 수정하지 않음)
    if ([string]::IsNullOrWhiteSpace($TargetVmx) -and $Action -eq "Menu") {
        $TargetVmx = Read-Host "`n점검할 VMware .vmx 파일 경로를 입력하세요 (건너뛰려면 Enter)"
    }

    if (-not [string]::IsNullOrWhiteSpace($TargetVmx)) {
        $TargetVmx = $TargetVmx.Trim('"')
        if (Test-Path -LiteralPath $TargetVmx -PathType Leaf) {
            $vmxContent = Get-Content -LiteralPath $TargetVmx -Raw
            if ($vmxContent -match '(?im)^\s*vhv\.enable\s*=\s*"TRUE"') {
                Write-CheckResult ".vmx Nested VT-x 설정" "PASS" 'vhv.enable = "TRUE" 확인됨'
            } else {
                Write-CheckResult ".vmx Nested VT-x 설정" "WARN" 'vhv.enable = "TRUE" 없음 (VM 설정 > Processors > Virtualize Intel VT-x/EPT 를 직접 체크하세요)'
            }
        } else {
            Write-CheckResult ".vmx 파일 경로" "FAIL" "파일을 찾을 수 없음: $TargetVmx"
            $allPass = $false
        }
    }

    # 부팅 메뉴 모드: VMware 항목으로 부팅한 경우 항목별 설정의 유효성을 기록
    $cfg = Get-BootMenuConfig
    if ($null -ne $cfg -and (Test-BootMenuInUse)) {
        $role = Get-CurrentBootRole
        if ($role -eq "Vmware") {
            if ($st.HypervisorPresent) {
                Write-CheckResult "항목별 BCD 설정 유효성" "FAIL" "VMware 항목인데도 Hypervisor가 실행 중입니다. -Action ToVMware -DisableVbsRegistry (전역) 를 사용하세요."
            } else {
                Write-CheckResult "항목별 BCD 설정 유효성" "PASS" "BCD 설정만으로 Hypervisor 해제됨 (전역 레지스트리 변경 불필요)"
            }
        } elseif ($role -eq "Wsl") {
            Write-CheckResult "부팅 항목" "WARN" "현재 WSL2/Docker 항목으로 부팅됨. 이 테스트는 VMware 항목으로 부팅해 실행해야 의미가 있습니다."
            $allPass = $false
        }
    }

    Write-Host ""
    if ($allPass) {
        Write-Host "▶ 최종 결과: VMware Guest CPU 가상화(Nested VT-x) 실습 준비 완료!" -ForegroundColor Green
    } else {
        Write-Host "▶ 최종 결과: 전환 또는 추가 조치가 필요합니다 (위 FAIL 항목 확인)" -ForegroundColor Red
    }
}

# ==============================================================================
# 6. 보너스: Windows 부팅 선택 메뉴(Dual Boot Entry) 자동 구성
# ==============================================================================
function Setup-DualBootMenu {
    Write-Section "부팅 시 환경 선택 메뉴(Dual Boot Entry) 생성"
    Write-Host "부팅 화면에서 모드를 선택할 수 있도록 항목을 둘로 나눕니다." -ForegroundColor Gray
    Write-Host "  - WSL2/Docker 항목 : hypervisorlaunchtype auto" -ForegroundColor Gray
    Write-Host "  - VMware 항목      : hypervisorlaunchtype off + vsmlaunchtype off" -ForegroundColor Gray

    if (Test-BootMenuInUse) {
        Write-CheckResult "부팅 항목 확인" "WARN" "이미 부팅 선택 메뉴가 구성되어 있습니다 ($BootEntryFile)."
        return
    }

    # 현재 부팅된 항목을 WSL2/Docker 용 원본으로 사용 (GUID 를 저장해 이후 항목을 명시적으로 지정)
    $wslGuid = Get-BcdIdentifier "{current}"
    if (-not $wslGuid) {
        Write-CheckResult "현재 부팅 항목" "FAIL" "bcdedit 에서 현재 항목의 GUID 를 확인하지 못했습니다."
        return
    }

    $copy = Invoke-Native bcdedit @("/copy", "{current}", "/d", "Windows - VMware Native (Hypervisor OFF)")
    if ($copy.ExitCode -eq 0 -and $copy.Output -match "\{[0-9a-fA-F-]+\}") {
        $newGuid = $Matches[0].ToLower()

        # 원본: Hypervisor ON
        Set-BcdValue -Id $wslGuid -Name "description"          -Value "Windows - WSL2 / Docker (Hypervisor ON)" | Out-Null
        Set-BcdValue -Id $wslGuid -Name "hypervisorlaunchtype" -Value "auto" | Out-Null
        Invoke-Native bcdedit @("/deletevalue", $wslGuid, "vsmlaunchtype") | Out-Null

        # 복사본: Hypervisor OFF / VSM OFF
        Set-BcdValue -Id $newGuid -Name "hypervisorlaunchtype" -Value "off" | Out-Null
        Set-BcdValue -Id $newGuid -Name "vsmlaunchtype"        -Value "off" | Out-Null
        Invoke-Native bcdedit @("/timeout", "5") | Out-Null

        Save-BootMenuConfig ([PSCustomObject]@{
            CreatedAt  = (Get-Date).ToString("o")
            WslGuid    = $wslGuid
            VmwareGuid = $newGuid
        })

        Write-CheckResult "WSL2/Docker 항목" "PASS" "GUID: $wslGuid (Hypervisor ON)"
        Write-CheckResult "VMware 항목"      "PASS" "GUID: $newGuid (Hypervisor OFF / VSM OFF)"
        Write-CheckResult "부팅 메뉴 대기시간" "PASS" "5초 설정 완료"
        Write-Host ""
        Write-Host "다음 단계:" -ForegroundColor Cyan
        Write-Host "  1) 재부팅하여 'Windows - VMware Native (Hypervisor OFF)' 항목을 선택" -ForegroundColor Gray
        Write-Host "  2) 관리자 PowerShell 에서 -Action TestVMware 실행 (항목별 설정의 유효성이 기록됨)" -ForegroundColor Gray
        Write-Host "  3) Hypervisor 가 켜져 있으면 -Action ToVMware -DisableVbsRegistry (전역, 두 항목 모두 영향)" -ForegroundColor Gray
        Write-Host "※ HVCI/WindowsHello 레지스트리와 GPO 는 항목별로 나눌 수 없습니다." -ForegroundColor Yellow
    } else {
        Write-CheckResult "부팅 항목 생성" "FAIL" $copy.Output
    }
}

function Remove-DualBootMenu {
    Write-Section "부팅 선택 메뉴 제거"
    $cfg = Get-BootMenuConfig
    if ($null -eq $cfg) {
        Write-CheckResult "부팅 선택 메뉴" "INFO" "구성되어 있지 않습니다."
        return
    }
    if (-not (Test-BootMenuInUse) -or (Get-CurrentBootRole) -ne "Wsl") {
        Write-CheckResult "부팅 선택 메뉴 제거" "FAIL" "두 부팅 항목이 확인되고 WSL2/Docker 항목으로 부팅한 상태에서 실행하세요."
        return
    }
    $r = Invoke-Native bcdedit @("/delete", $cfg.VmwareGuid)
    if ($r.ExitCode -eq 0) {
        Remove-Item -Path $BootEntryFile -Force -ErrorAction SilentlyContinue
        Write-CheckResult "VMware 항목 삭제" "PASS" $cfg.VmwareGuid
        Write-Host "※ 남은 항목의 설명/hypervisorlaunchtype 은 그대로 유지됩니다. 필요하면 ToWslDocker / ToVMware 로 다시 전환하세요." -ForegroundColor Yellow
    } else {
        Write-CheckResult "VMware 항목 삭제" "FAIL" $r.Output
    }
}

# ==============================================================================
# 메인 실행 분기
# ==============================================================================
function Invoke-BootChange {
    param([string]$Operation, [scriptblock]$Block)
    if (-not $script:BootSwitchCmdlet.ShouldProcess($env:COMPUTERNAME, $Operation)) { return }

    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = [Security.Principal.WindowsPrincipal]::new($identity)
    if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw '관리자 권한으로 PowerShell을 열고 다시 실행하세요.'
    }

    if (-not $RecoveryKeyReady) {
        $protection = $null
        try {
            if (Get-Command Get-BitLockerVolume -ErrorAction SilentlyContinue) {
                $protection = (Get-BitLockerVolume -MountPoint $env:SystemDrive).ProtectionStatus
            } else {
                $volume = Get-CimInstance -Namespace 'root/CIMV2/Security/MicrosoftVolumeEncryption' `
                    -ClassName Win32_EncryptableVolume -Filter "DriveLetter = '$env:SystemDrive'"
                if ($volume) { $protection = $volume.ProtectionStatus }
                else { $protection = 'Off' }
            }
        } catch { }
        if ($null -eq $protection -or [string]$protection -notin 'Off', '0') {
            throw '시스템 드라이브의 BitLocker 보호가 켜져 있거나 상태를 확인할 수 없습니다. 복구 키를 확인한 뒤 -RecoveryKeyReady를 지정하세요.'
        }
    }
    & $Block
}

$script:BootSwitchCmdlet = $PSCmdlet

function Invoke-Safe {
    param([scriptblock]$Block)
    try {
        & $Block
    } catch {
        Write-Host ""
        Write-Host "[오류] $($_.Exception.Message)" -ForegroundColor Red
        if ($Action -ne "Menu") { throw }
        if ($_.InvocationInfo) {
            Write-Host "  위치: $($_.InvocationInfo.PositionMessage)" -ForegroundColor DarkRed
        }
    }
}

function Show-Menu {
    while ($true) {
        Write-Section "실습용 가상화 환경 전환 도구 (WSL2/Docker <-> VMware)"
        Write-Host "  1. 현재 상태 확인 (Hypervisor / VBS / BCD / 기능)"
        Write-Host "  2. [전환] Hypervisor ON  -> WSL2 + Docker Desktop 모드"
        Write-Host "  3. [테스트] WSL2 + Docker Desktop 동작 검증"
        Write-Host "  4. [전환] Hypervisor OFF -> VMware Guest CPU 가상화 모드"
        Write-Host "  5. [테스트] VMware Guest CPU 가상화(Nested VT-x) 검증"
        Write-Host "  6. [편의] 부팅 선택 메뉴 생성 (재부팅 시 모드 바로 선택)"
        Write-Host "  7. [편의] 부팅 선택 메뉴 제거"
        Write-Host "  0. 종료"
        Write-Host ""
        $choice = Read-Host "메뉴 번호를 선택하세요"

        switch ($choice) {
            "1" { Invoke-Safe { Show-Status } }
            "2" { Invoke-Safe { Invoke-BootChange "WSL2/Docker 부팅 모드 설정" { Enable-WslDockerMode } } }
            "3" { Invoke-Safe { Test-WslDockerMode } }
            "4" { Invoke-Safe { Invoke-BootChange "VMware 부팅 모드 설정" { Enable-VMwareMode } } }
            "5" { Invoke-Safe { Test-VMwareMode } }
            "6" { Invoke-Safe { Invoke-BootChange "Windows 부팅 메뉴 생성" { Setup-DualBootMenu } } }
            "7" { Invoke-Safe { Invoke-BootChange "Windows 부팅 메뉴 제거" { Remove-DualBootMenu } } }
            "0" { }
            default { Write-Host "올바른 번호를 입력하세요." -ForegroundColor Red }
        }
        if ($choice -eq "0") { break }
    }
}

switch ($Action) {
    "Menu"          { Show-Menu }
    "Status"        { Invoke-Safe { Show-Status } }
    "ToWslDocker"   { Invoke-Safe { Invoke-BootChange "WSL2/Docker 부팅 모드 설정" { Enable-WslDockerMode } } }
    "ToVMware"      { Invoke-Safe { Invoke-BootChange "VMware 부팅 모드 설정" { Enable-VMwareMode } } }
    "TestWslDocker" { Invoke-Safe { Test-WslDockerMode } }
    "TestVMware"    { Invoke-Safe { Test-VMwareMode -TargetVmx $VmxPath } }
    "SetupBootMenu" { Invoke-Safe { Invoke-BootChange "Windows 부팅 메뉴 생성" { Setup-DualBootMenu } } }
    "RemoveBootMenu" { Invoke-Safe { Invoke-BootChange "Windows 부팅 메뉴 제거" { Remove-DualBootMenu } } }
}
