@echo off
chcp 65001 >nul
REM WorkBuddy2API Panel 一键启动（Windows 双击）
REM 绕过 PowerShell 执行策略，调用 start.ps1
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0start.ps1"
pause
