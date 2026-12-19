@echo off
chcp 65001 >nul
REM WorkBuddy2API Panel 一键停止（Windows 双击）
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0stop.ps1"
pause
