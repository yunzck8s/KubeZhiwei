@echo off
setlocal EnableDelayedExpansion

REM Build kubea-server (and kubea-agent-sidecar by default) images and package into tar.gz.
REM For embedded middleware subchart images (PostgreSQL / Valkey / RustFS), run scripts\build-deps-images.bat separately.
REM Usage:
REM   scripts\build-images.bat <amd|arm> <tag> [--no-agent]

set "ARCH=%~1"
set "TAG=%~2"
set "OPT=%~3"
set "EXTRA=%~4"

if not "%EXTRA%"=="" goto :usage

if "%ARCH%"=="amd" (
    set "PLATFORM=linux/amd64"
    goto :check_tag
)
if "%ARCH%"=="arm" (
    set "PLATFORM=linux/arm64"
    goto :check_tag
)
goto :usage

:check_tag
if "%TAG%"=="" goto :usage

set "WITH_AGENT=1"
if "%OPT%"=="" goto :prepare
if "%OPT%"=="--no-agent" (
    set "WITH_AGENT=0"
    goto :prepare
)
goto :usage

:prepare
for %%I in ("%~dp0..") do set "ROOT=%%~fI"
if not defined IMAGE_REGISTRY set "IMAGE_REGISTRY=ghcr.io/yunzck8s"
set "REGISTRY=%IMAGE_REGISTRY%"
if "%REGISTRY:~-1%"=="/" set "REGISTRY=%REGISTRY:~0,-1%"
set "SERVER_IMG=%REGISTRY%/kubea:%TAG%"
set "SIDECAR_IMG=%REGISTRY%/kubea-agent-sidecar:%TAG%"

set "OUT_DIR=%ROOT%\dist"
set "OUT_NAME=kubea-images-%TAG%-%ARCH%64.tar.gz"
set "OUT=%OUT_DIR%\%OUT_NAME%"

if not exist "%OUT_DIR%" mkdir "%OUT_DIR%"

set "GZIP_EXE="
where gzip >nul 2>nul
if %ERRORLEVEL% equ 0 (
    set "GZIP_EXE=gzip"
) else if exist "C:\Program Files\Git\usr\bin\gzip.exe" (
    set "GZIP_EXE=C:\Program Files\Git\usr\bin\gzip.exe"
)

if "%WITH_AGENT%"=="0" goto :build_no_agent

echo [1/2] Building kubea-server [%PLATFORM%] ...
call docker build --platform "%PLATFORM%" -t "%SERVER_IMG%" "%ROOT%"
if errorlevel 1 exit /b 1

echo [2/2] Building kubea-agent-sidecar [%PLATFORM%] ...
call docker build --platform "%PLATFORM%" -t "%SIDECAR_IMG%" "%ROOT%\agent-sidecar"
if errorlevel 1 exit /b 1

echo Packaging images to %OUT% ...
call :save_and_gzip "%OUT%" "%SERVER_IMG%" "%SIDECAR_IMG%"
if errorlevel 1 exit /b 1
goto :done

:build_no_agent
echo Building kubea-server [%PLATFORM%] [--no-agent, skipping sidecar] ...
call docker build --platform "%PLATFORM%" -t "%SERVER_IMG%" "%ROOT%"
if errorlevel 1 exit /b 1

echo Packaging kubea-server image to %OUT% ...
call :save_and_gzip "%OUT%" "%SERVER_IMG%"
if errorlevel 1 exit /b 1

:done
for /f "usebackq delims=" %%S in (`powershell -NoProfile -Command "$b=(Get-Item -LiteralPath '%OUT%').Length; if($b -ge 1GB){'{0:N1}G' -f ($b/1GB)}elseif($b -ge 1MB){'{0:N1}M' -f ($b/1MB)}elseif($b -ge 1KB){'{0:N1}K' -f ($b/1KB)}else{'{0}B' -f $b}"`) do set "HUMAN_SIZE=%%S"

echo Done: %OUT% [%HUMAN_SIZE%]
echo   Load on target host: docker load -i %OUT_NAME%
echo   Offline Helm deploy: helm upgrade --install kubea deploy/helm/kubea -f deploy/helm/kubea/examples/values-offline.yaml --set global.imageRegistry=%REGISTRY% --set server.image.tag=%TAG% --set sidecar.image.tag=%TAG%
exit /b 0

:save_and_gzip
set "DEST_GZ=%~1"
set "IMG_1=%~2"
set "IMG_2=%~3"
if defined GZIP_EXE (
    if "%IMG_2%"=="" (
        call docker save "%IMG_1%" | "%GZIP_EXE%" > "%DEST_GZ%"
    ) else (
        call docker save "%IMG_1%" "%IMG_2%" | "%GZIP_EXE%" > "%DEST_GZ%"
    )
    exit /b !ERRORLEVEL!
)
set "TMP_TAR=%DEST_GZ%.tmp.tar"
if "%IMG_2%"=="" (
    call docker save -o "!TMP_TAR!" "%IMG_1%"
) else (
    call docker save -o "!TMP_TAR!" "%IMG_1%" "%IMG_2%"
)
if errorlevel 1 (
    if exist "!TMP_TAR!" del /f /q "!TMP_TAR!"
    exit /b 1
)
powershell -NoProfile -Command "$ErrorActionPreference='Stop'; $in=[IO.File]::OpenRead('!TMP_TAR!'); try { $out=[IO.File]::Create('%DEST_GZ%'); try { $gz=New-Object IO.Compression.GZipStream($out,[IO.Compression.CompressionMode]::Compress); try { $in.CopyTo($gz) } finally { $gz.Dispose() } } finally { $out.Dispose() } } finally { $in.Dispose() }"
set "PS_ERR=!ERRORLEVEL!"
if exist "!TMP_TAR!" del /f /q "!TMP_TAR!"
exit /b !PS_ERR!

:usage
echo Usage: %~nx0 ^<amd^|arm^> ^<tag^> [--no-agent] 1>&2
exit /b 1
