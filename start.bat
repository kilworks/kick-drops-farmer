@echo off
title clawd
cd /d "%~dp0"

if not exist clawd.exe (
  echo clawd.exe is missing. Download it from the Releases page of the repository
  echo and put it next to this file.
  pause
  exit /b 1
)

rem First run: turn a cookie export into accounts.json.
if not exist accounts.json (
  if not exist cookies.json (
    type nul > cookies.json
    echo First run.
    echo  1. Log in on https://kick.com in Chrome.
    echo  2. Open the EditThisCookie extension on that tab and click Export.
    echo  3. Paste into the Notepad window that opens, save, close it.
    echo  4. Run start.bat again.
    notepad cookies.json
    pause
    exit /b 0
  )
  clawd.exe -add cookies.json -name main
  if errorlevel 1 (
    echo Import failed: check that cookies.json holds the export while logged in.
    pause
    exit /b 1
  )
  rem The export holds the login session: no need to keep it once imported.
  del cookies.json
)

rem One clawd per account: start it only if it is not already running.
tasklist /fi "imagename eq clawd.exe" | find /i "clawd.exe" >nul
if errorlevel 1 (
  start "clawd" /min cmd /c "clawd.exe >> clawd.log 2>&1"
  timeout /t 3 /nobreak >nul
)

powershell -NoProfile -ExecutionPolicy Bypass -File clawd-ui.ps1
