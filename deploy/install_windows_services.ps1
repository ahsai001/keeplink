param(
    [string]$InstallDir = "C:\Aplikasi\KeepLink"
)

$ErrorActionPreference = "Stop"

# Registers KeepLink Gateway + Blue/Green Relays as auto-start & auto-restart SYSTEM tasks
# (survives reboots and auto-restarts on unexpected exit/crash).
$tasks = @(
    @{
        Name = "KeepLink_Relay_Blue"
        Exe  = "$InstallDir\keeplink-relay.exe"
        Args = "-config `"$InstallDir\relay-blue.json`" -no-browser"
    },
    @{
        Name = "KeepLink_Relay_Green"
        Exe  = "$InstallDir\keeplink-relay.exe"
        Args = "-config `"$InstallDir\relay-green.json`" -no-browser"
    },
    @{
        Name = "KeepLink_Gateway"
        Exe  = "$InstallDir\keeplink-gateway.exe"
        Args = "-config `"$InstallDir\gateway.json`" -no-browser"
    }
)

foreach ($t in $tasks) {
    $act = New-ScheduledTaskAction -Execute $t.Exe -Argument $t.Args -WorkingDirectory $InstallDir
    $trg = New-ScheduledTaskTrigger -AtStartup
    $pri = New-ScheduledTaskPrincipal -UserId "SYSTEM" -LogonType ServiceAccount -RunLevel Highest
    $set = New-ScheduledTaskSettingsSet `
        -AllowStartIfOnBatteries `
        -DontStopIfGoingOnBatteries `
        -StartWhenAvailable `
        -ExecutionTimeLimit ([TimeSpan]::Zero) `
        -RestartCount 999 `
        -RestartInterval (New-TimeSpan -Minutes 1)

    Register-ScheduledTask -TaskName $t.Name `
        -Action $act `
        -Trigger $trg `
        -Principal $pri `
        -Settings $set `
        -Description "KeepLink Always-On Daemon ($($t.Name))" `
        -Force | Out-Null

    Write-Host "Registered auto-restart daemon task: $($t.Name)"
}
