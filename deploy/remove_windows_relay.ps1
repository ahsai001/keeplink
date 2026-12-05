param(
    [Parameter(Mandatory = $true)]
    [string]$SlotName
)

$ErrorActionPreference = "Stop"

$taskName = "KeepLink_Relay_$SlotName"
if (Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue) {
    Stop-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
    Unregister-ScheduledTask -TaskName $taskName -Confirm:$false
    Write-Host "Stopped & removed Windows daemon task: $taskName"
} else {
    Write-Host "Task not found: $taskName"
}
