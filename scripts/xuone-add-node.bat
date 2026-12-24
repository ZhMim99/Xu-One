@echo off
setlocal EnableExtensions
title Xu-One / Xu - add server node (interactive)
cd /d "%~dp0"

echo ======================================================================
echo   Xu-One / Xu  -  add a server node (interactive)
echo   Prereq: install-server.sh was run on that server (has /etc/xu-one/client-bundle)
echo   This script: ssh to server -^> fetch configs -^> local tasks -^> add FlClash nodes
echo ======================================================================
echo.

set "TRIES=0"
:askname
set "NODE="
set /p "NODE=1/4 node name (letters/digits, e.g. sglite): "
if not "%NODE%"=="" goto askip
set /a TRIES+=1
if %TRIES% GEQ 3 goto cancel
goto askname

:askip
set "TRIES=0"
set "IP="
set /p "IP=2/4 server IP or domain: "
if not "%IP%"=="" goto askport
set /a TRIES+=1
if %TRIES% GEQ 3 goto cancel
goto askip

:askport
set "SPORT="
set /p "SPORT=3/4 SSH port [Enter = 22]: "
if "%SPORT%"=="" set "SPORT=22"

set "SUSER="
set /p "SUSER=4/4 SSH user [Enter = root]: "
if "%SUSER%"=="" set "SUSER=root"

echo.
echo   Node: %NODE%   ^<==   %SUSER%@%IP%:%SPORT%
echo   You will be asked for the SSH password once (input is hidden).
echo.
set "GO="
set /p "GO=Press Enter to start, type n to cancel: "
if /i "%GO%"=="n" exit /b 0

if not exist "%~dp0onekey-windows.bat" (
  echo [ERROR] onekey-windows.bat not found in %~dp0
  pause
  exit /b 1
)

call "%~dp0onekey-windows.bat" -Node %NODE% -Ssh %SUSER%@%IP% -SshPort %SPORT%
exit /b %ERRORLEVEL%

:cancel
echo.
echo [cancelled] no input given, exit.
exit /b 1