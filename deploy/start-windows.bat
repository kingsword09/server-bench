@echo off
setlocal
cd /d "%~dp0"
"%~dp0server-bench.exe" -open %*
if errorlevel 1 pause
